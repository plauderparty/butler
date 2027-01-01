// SPDX-License-Identifier: GPL-3.0-or-later

package publicsite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/id"
)

const (
	avatarIndexVersion = 1
	avatarWorkers      = 2
	avatarQueueSize    = 128
	avatarFetchTimeout = 20 * time.Second
	avatarRetryBase    = 15 * time.Second
	avatarRetryMax     = time.Hour
)

type avatarRecord struct {
	SourceURL string `json:"source_url"`
	Digest    string `json:"digest"`
}

type avatarIndex struct {
	Version int                     `json:"version"`
	Records map[string]avatarRecord `json:"records"`
}

type avatarJob struct {
	Token  string
	Source string
}

type avatarRetry struct {
	Source   string
	Attempts int
	Next     time.Time
}

type avatarDownloadFunc func(context.Context, id.ContentURI, int64) ([]byte, error)

// avatarManager owns the persistent public avatar cache. It only accepts
// entries explicitly handed to it from a published directory snapshot. Source
// media URLs remain internal and never enter an Entry.
type avatarManager struct {
	filesDir  string
	indexPath string
	log       zerolog.Logger
	download  avatarDownloadFunc
	trigger   func()

	mu          sync.Mutex
	records     map[string]avatarRecord
	desired     map[string]string
	retry       map[string]avatarRetry
	retryTimers map[string]*time.Timer
	inflight    map[string]struct{}
	pruned      bool

	jobs    chan avatarJob
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	started bool
}

func newAvatarManager(cacheRoot string, download avatarDownloadFunc, trigger func(), log zerolog.Logger) *avatarManager {
	root := filepath.Join(cacheRoot, "public-avatars")
	m := &avatarManager{
		filesDir:    filepath.Join(root, "files"),
		indexPath:   filepath.Join(root, "index.json"),
		log:         log.With().Str("component", "public-avatars").Logger(),
		download:    download,
		trigger:     trigger,
		records:     make(map[string]avatarRecord),
		desired:     make(map[string]string),
		retry:       make(map[string]avatarRetry),
		retryTimers: make(map[string]*time.Timer),
		inflight:    make(map[string]struct{}),
		jobs:        make(chan avatarJob, avatarQueueSize),
	}
	m.loadIndex()
	return m
}

func (m *avatarManager) start(ctx context.Context) {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.ctx, m.cancel = context.WithCancel(ctx)
	m.started = true
	m.wg.Add(avatarWorkers)
	runCtx := m.ctx
	m.mu.Unlock()
	for i := 0; i < avatarWorkers; i++ {
		go func() {
			defer m.wg.Done()
			m.runWorker(runCtx)
		}()
	}
}

func (m *avatarManager) wait() {
	m.mu.Lock()
	cancel := m.cancel
	for token, timer := range m.retryTimers {
		timer.Stop()
		delete(m.retryTimers, token)
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

func (m *avatarManager) runWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-m.jobs:
			m.process(ctx, job)
		}
	}
}

func (m *avatarManager) loadIndex() {
	data, err := os.ReadFile(m.indexPath)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		m.log.Warn().Err(err).Msg("failed to read avatar cache index")
		return
	}
	var index avatarIndex
	if err := json.Unmarshal(data, &index); err != nil || index.Version != avatarIndexVersion {
		m.log.Warn().Msg("ignoring invalid avatar cache index")
		return
	}
	for token, rec := range index.Records {
		if !validAvatarToken(token) || !validAvatarRecord(rec) {
			continue
		}
		file, err := os.Open(m.avatarPath(rec.Digest))
		if err != nil {
			continue
		}
		hash := sha256.New()
		_, copyErr := io.Copy(hash, file)
		_ = file.Close()
		if copyErr != nil || hex.EncodeToString(hash.Sum(nil)) != rec.Digest {
			continue
		}
		m.records[token] = rec
	}
}

func validAvatarRecord(rec avatarRecord) bool {
	return validAvatarDigest(rec.Digest) && len(rec.SourceURL) <= 2048 && validMXC(rec.SourceURL)
}

func validAvatarToken(token string) bool {
	if len(token) != 12 {
		return false
	}
	for _, char := range token {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func validAvatarDigest(digest string) bool {
	if len(digest) != sha256.Size*2 {
		return false
	}
	for _, char := range digest {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func avatarFileName(digest string) string {
	return digest + ".png"
}

func avatarPublicPath(token, digest string) string {
	return "/avatars/" + token + "/" + avatarFileName(digest)
}

func (m *avatarManager) avatarPath(digest string) string {
	return filepath.Join(m.filesDir, avatarFileName(digest))
}

// attach fills in URLs for avatars already present in the persistent cache.
// It never fetches and never mutates persistent state.
func (m *avatarManager) attach(snap *Snapshot, sourceOf func(id.RoomID) (string, bool)) map[string]string {
	desired := make(map[string]string)
	if snap == nil {
		return desired
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var walk func([]*Entry)
	walk = func(entries []*Entry) {
		for _, entry := range entries {
			if entry == nil {
				continue
			}
			entry.AvatarURL = ""
			if source, ok := sourceOf(entry.RoomID); ok && validAvatarSource(source) {
				desired[entry.Anchor] = source
				if rec, ok := m.records[entry.Anchor]; ok &&
					rec.SourceURL == source && validAvatarDigest(rec.Digest) {
					if _, err := os.Stat(m.avatarPath(rec.Digest)); err == nil {
						entry.AvatarURL = avatarPublicPath(entry.Anchor, rec.Digest)
					}
				}
			}
			walk(entry.Children)
		}
	}
	walk(snap.Communities)
	walk(snap.Rooms)
	return desired
}

func validAvatarSource(source string) bool {
	return source != "" && len(source) <= 2048 && validMXC(source)
}

func validMXC(raw string) bool {
	parsed, err := id.ParseContentURI(raw)
	if err != nil || parsed.IsEmpty() || strings.ContainsAny(parsed.Homeserver, "/\\?#\x00\r\n\t ") {
		return false
	}
	return !strings.ContainsAny(parsed.FileID, "/\\?#\x00\r\n\t ")
}

// syncPublished reconciles persistent state with a successfully published
// snapshot. Removal and replacement happen here, never on transient snapshot
// failures. Missing avatars are fetched asynchronously.
func (m *avatarManager) syncPublished(desired map[string]string) {
	now := time.Now()
	var queue []avatarJob
	m.mu.Lock()
	changed := false
	for token, rec := range m.records {
		source, ok := desired[token]
		if !ok || rec.SourceURL != source {
			delete(m.records, token)
			changed = true
		}
	}
	for token, source := range desired {
		rec, ok := m.records[token]
		if !ok || rec.SourceURL != source {
			continue
		}
		if _, err := os.Stat(m.avatarPath(rec.Digest)); err != nil {
			delete(m.records, token)
			changed = true
		}
	}
	for token, retry := range m.retry {
		source, ok := desired[token]
		if !ok || retry.Source != source {
			m.clearRetryLocked(token)
		}
	}
	m.desired = make(map[string]string, len(desired))
	tokens := make([]string, 0, len(desired))
	for token, source := range desired {
		m.desired[token] = source
		tokens = append(tokens, token)
	}
	sort.Strings(tokens)
	for _, token := range tokens {
		source := desired[token]
		if rec, ok := m.records[token]; ok && rec.SourceURL == source {
			continue
		}
		if retry, ok := m.retry[token]; ok && retry.Source == source && now.Before(retry.Next) {
			continue
		}
		job := avatarJob{Token: token, Source: source}
		if _, ok := m.inflight[avatarJobKey(job)]; ok {
			continue
		}
		queue = append(queue, job)
	}
	var persistErr error
	persist := changed || !m.pruned
	if persist {
		persistErr = m.persistLocked()
	}
	if persist && persistErr == nil {
		m.pruneFilesLocked()
		m.pruned = true
	}
	m.mu.Unlock()

	if persistErr != nil {
		m.log.Error().Err(persistErr).Msg("failed to persist avatar cache index")
	}
	for _, job := range queue {
		m.enqueue(job)
	}
}

func avatarJobKey(job avatarJob) string {
	return job.Token + "\x00" + job.Source
}

func (m *avatarManager) enqueue(job avatarJob) {
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return
	}
	key := avatarJobKey(job)
	if _, exists := m.inflight[key]; exists {
		m.mu.Unlock()
		return
	}
	select {
	case m.jobs <- job:
		m.inflight[key] = struct{}{}
		m.mu.Unlock()
	default:
		// Queue is saturated; retry through a normal snapshot refresh shortly
		// instead of silently dropping the avatar forever.
		ctx := m.ctx
		m.mu.Unlock()
		if ctx == nil || ctx.Err() == nil {
			time.AfterFunc(time.Second, m.triggerRefresh)
		}
	}
}

func (m *avatarManager) sourceStillDesired(job avatarJob) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	current, ok := m.desired[job.Token]
	return ok && current == job.Source
}

func (m *avatarManager) process(ctx context.Context, job avatarJob) {
	key := avatarJobKey(job)
	defer func() {
		m.mu.Lock()
		delete(m.inflight, key)
		m.mu.Unlock()
	}()
	if !m.sourceStillDesired(job) {
		return
	}
	if m.download == nil {
		m.retryLater(job, errors.New("avatar downloader unavailable"))
		return
	}
	uri, err := id.ParseContentURI(job.Source)
	if err != nil || uri.IsEmpty() {
		m.retryLater(job, fmt.Errorf("invalid avatar URI"))
		return
	}
	fetchCtx, cancel := context.WithTimeout(ctx, avatarFetchTimeout)
	data, err := m.download(fetchCtx, uri, maxAvatarSourceBytes)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		m.retryLater(job, err)
		return
	}
	encoded, digest, err := prepareAvatar(data)
	if err != nil {
		m.retryLater(job, err)
		return
	}
	m.mu.Lock()
	current, ok := m.desired[job.Token]
	if !ok || current != job.Source {
		m.mu.Unlock()
		return
	}
	path := m.avatarPath(digest)
	if err := writeFileAtomic(path, encoded, 0o640); err != nil {
		m.mu.Unlock()
		m.retryLater(job, err)
		return
	}
	record := avatarRecord{SourceURL: job.Source, Digest: digest}
	changed := m.records[job.Token] != record
	if changed {
		m.records[job.Token] = record
		m.clearRetryLocked(job.Token)
		m.pruned = false
	}
	err = nil
	if changed {
		err = m.persistLocked()
		if err == nil {
			m.pruneFilesLocked()
			m.pruned = true
		}
	}
	m.mu.Unlock()
	if changed {
		if err != nil {
			m.log.Error().Err(err).Msg("failed to persist avatar cache index")
		}
		m.triggerRefresh()
	}
}

func (m *avatarManager) retryLater(job avatarJob, cause error) {
	delay := avatarRetryBase
	m.mu.Lock()
	if !m.started {
		m.mu.Unlock()
		return
	}
	current, ok := m.desired[job.Token]
	if !ok || current != job.Source {
		m.mu.Unlock()
		return
	}
	retry := m.retry[job.Token]
	if retry.Source != job.Source {
		retry = avatarRetry{Source: job.Source}
	}
	retry.Attempts++
	delay = avatarRetryBase << min(retry.Attempts-1, 8)
	if delay > avatarRetryMax {
		delay = avatarRetryMax
	}
	retry.Next = time.Now().Add(delay)
	m.retry[job.Token] = retry
	if existing := m.retryTimers[job.Token]; existing != nil {
		existing.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		m.mu.Lock()
		if m.retryTimers[job.Token] != timer {
			m.mu.Unlock()
			return
		}
		delete(m.retryTimers, job.Token)
		retry, ok := m.retry[job.Token]
		ctx := m.ctx
		m.mu.Unlock()
		if ok && retry.Source == job.Source && (ctx == nil || ctx.Err() == nil) {
			m.triggerRefresh()
		}
	})
	m.retryTimers[job.Token] = timer
	m.mu.Unlock()
	m.log.Debug().Err(cause).Str("avatar", job.Token).Int("attempt", retry.Attempts).Msg("public avatar update deferred")
}

func (m *avatarManager) clearRetryLocked(token string) {
	delete(m.retry, token)
	if timer := m.retryTimers[token]; timer != nil {
		timer.Stop()
		delete(m.retryTimers, token)
	}
}

func (m *avatarManager) triggerRefresh() {
	if m.trigger != nil {
		m.trigger()
	}
}

func (m *avatarManager) persistLocked() error {
	index := avatarIndex{Version: avatarIndexVersion, Records: make(map[string]avatarRecord, len(m.records))}
	for token, rec := range m.records {
		index.Records[token] = rec
	}
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(m.indexPath, data, 0o640)
}

func (m *avatarManager) pruneFilesLocked() {
	referenced := make(map[string]struct{}, len(m.records))
	for _, rec := range m.records {
		referenced[avatarFileName(rec.Digest)] = struct{}{}
	}
	entries, err := os.ReadDir(m.filesDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			m.log.Warn().Err(err).Msg("failed to scan avatar cache files")
		}
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if _, ok := referenced[name]; ok {
			continue
		}
		if err := os.Remove(filepath.Join(m.filesDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			m.log.Warn().Err(err).Msg("failed to remove unused avatar cache file")
		}
	}
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tempName := file.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempName)
		}
	}()
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempName, path); err != nil {
		return err
	}
	cleanup = false
	if directory, err := os.Open(dir); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}

// open returns a cached avatar file only when the published record still
// references that exact digest.
func (m *avatarManager) open(token, digest string) (*os.File, error) {
	m.mu.Lock()
	rec, ok := m.records[token]
	m.mu.Unlock()
	if !ok || rec.Digest != digest {
		return nil, os.ErrNotExist
	}
	return os.Open(m.avatarPath(digest))
}
