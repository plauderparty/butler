// SPDX-License-Identifier: GPL-3.0-or-later

package appservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/dbutil"
	"go.mau.fi/util/exhttp"
	"maunium.net/go/mautrix"
	mautrixas "maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/id"
	"maunium.net/go/mautrix/sqlstatestore"
)

const maxTransactionBytes = 64 << 20

// Config holds the runtime configuration for the appservice endpoint.
type Config struct {
	RegistrationPath string
	HomeserverURL    string
	ServerName       string
	BotUserID        id.UserID
	Listen           string
	SocketMode       os.FileMode
	Transactions     bool
	E2EE             bool
}

// Status is the safe operational state exposed in superuser diagnostics.
type Status struct {
	RegistrationLoaded bool   `json:"registration_loaded"`
	ListenerReady      bool   `json:"listener_ready"`
	Connected          bool   `json:"connected"`
	LastError          string `json:"last_error,omitempty"`
}

// Service owns the appservice registration, HSL<->AS HTTP endpoint and the
// shared SQL state store used by appservice intents and cryptohelper.
type Service struct {
	cfg    Config
	reg    *mautrixas.Registration
	as     *mautrixas.AppService
	state  *sqlstatestore.SQLStateStore
	listen ListenSpec
	log    zerolog.Logger

	txnCache *mautrixas.TransactionIDCache

	handlerMu     sync.RWMutex
	handler       TransactionHandler
	ctx           context.Context
	mu            sync.RWMutex
	listenerReady bool
	lastErr       string
	server        *http.Server
	listener      net.Listener
	wg            sync.WaitGroup

	connectedAtomic atomic.Bool
}

// NewService loads and validates the registration and constructs the
// appservice endpoint without opening a network listener yet.
func NewService(cfg Config, db *dbutil.Database, log zerolog.Logger) (*Service, error) {
	if db == nil {
		return nil, errors.New("appservice database handle is nil")
	}
	if cfg.SocketMode == 0 {
		cfg.SocketMode = 0o660
	}
	reg, err := LoadRegistration(cfg.RegistrationPath, cfg.BotUserID, cfg.ServerName)
	if err != nil {
		return nil, err
	}
	listen, err := ParseListen(cfg.Listen)
	if err != nil {
		return nil, err
	}
	if cfg.Transactions && cfg.E2EE {
		if !reg.MSC3202 || !reg.EphemeralEvents {
			return nil, errors.New("transactions event mode with E2EE requires receive_ephemeral: true and org.matrix.msc3202: true in the registration (regenerate it with `butler appservice registration`)")
		}
	}
	logger := log.With().Str("component", "appservice").Logger()
	state := sqlstatestore.NewSQLStateStore(db,
		dbutil.ZeroLogger(logger.With().Str("db_section", "matrix_state").Logger()), false)

	as := mautrixas.Create()
	as.HomeserverDomain = cfg.ServerName
	as.Registration = reg
	as.Log = logger
	as.StateStore = state
	as.Live = true
	as.Ready = false
	as.QueryHandler = botQueryHandler{bot: cfg.BotUserID}
	as.Host = mautrixas.HostConfig{}
	if listen.Network == "unix" {
		as.Host.Hostname = listen.UnixPath
	} else {
		host, portText, splitErr := net.SplitHostPort(listen.Address)
		if splitErr != nil {
			return nil, fmt.Errorf("parse appservice listen address: %w", splitErr)
		}
		var port uint16
		if _, scanErr := fmt.Sscanf(portText, "%d", &port); scanErr != nil {
			return nil, fmt.Errorf("parse appservice listen port: %w", scanErr)
		}
		as.Host.Hostname = host
		as.Host.Port = port
	}
	if err := as.SetHomeserverURL(cfg.HomeserverURL); err != nil {
		return nil, fmt.Errorf("configure homeserver URL for appservice: %w", err)
	}
	as.Router = http.NewServeMux()

	svc := &Service{
		cfg:      cfg,
		reg:      reg,
		as:       as,
		state:    state,
		listen:   listen,
		log:      logger,
		txnCache: mautrixas.NewTransactionIDCache(256),
	}
	svc.registerRoutes()
	return svc, nil
}

func (s *Service) registerRoutes() {
	mux := s.as.Router
	mux.HandleFunc("PUT /_matrix/app/v1/transactions/{txnID}", s.handleTransaction)
	mux.HandleFunc("GET /_matrix/app/v1/rooms/{roomAlias}", s.as.GetRoom)
	mux.HandleFunc("GET /_matrix/app/v1/users/{userID}", s.as.GetUser)
	mux.HandleFunc("POST /_matrix/app/v1/ping", s.as.PostPing)
	mux.HandleFunc("GET /_matrix/mau/live", s.as.GetLive)
	mux.HandleFunc("GET /_matrix/mau/ready", s.as.GetReady)
}

type botQueryHandler struct {
	bot id.UserID
}

func (q botQueryHandler) QueryAlias(id.RoomAlias) bool { return false }
func (q botQueryHandler) QueryUser(userID id.UserID) bool {
	return userID == q.bot
}

// TransactionHandler processes an authenticated homeserver transaction before
// it is acknowledged. Returning an error makes the homeserver retry the
// transaction; events already processed are protected by the inbox ledger.
type TransactionHandler func(ctx context.Context, txn *mautrixas.Transaction) error

// SetTransactionHandler installs the synchronous transaction processor. It
// must be called before Start.
func (s *Service) SetTransactionHandler(handler TransactionHandler) {
	s.handlerMu.Lock()
	s.handler = handler
	s.handlerMu.Unlock()
}

func (s *Service) transactionHandler() TransactionHandler {
	s.handlerMu.RLock()
	defer s.handlerMu.RUnlock()
	return s.handler
}

// Start upgrades the shared mautrix state store and starts the listener.
func (s *Service) Start(ctx context.Context) error {
	s.mu.Lock()
	s.ctx = ctx
	s.mu.Unlock()
	if err := s.state.Upgrade(ctx); err != nil {
		return fmt.Errorf("upgrade appservice state store: %w", err)
	}
	var (
		ln  net.Listener
		err error
	)
	if s.listen.Network == "unix" {
		if dir := filepath.Dir(s.listen.UnixPath); dir != "" && dir != "." {
			if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
				return fmt.Errorf("create appservice socket directory: %w", mkErr)
			}
		}
		_ = os.Remove(s.listen.UnixPath)
		ln, err = net.Listen("unix", s.listen.UnixPath)
		if err == nil {
			if chErr := os.Chmod(s.listen.UnixPath, s.cfg.SocketMode); chErr != nil {
				_ = ln.Close()
				_ = os.Remove(s.listen.UnixPath)
				return fmt.Errorf("set appservice socket permissions: %w", chErr)
			}
		}
	} else {
		ln, err = net.Listen("tcp", s.listen.Address)
	}
	if err != nil {
		return fmt.Errorf("listen on appservice address %q: %w", s.listen.Address, err)
	}

	server := &http.Server{
		Handler:           s.as.Router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}
	s.as.Ready = true
	s.mu.Lock()
	s.listener = ln
	s.server = server
	s.listenerReady = true
	s.lastErr = ""
	s.mu.Unlock()
	s.log.Info().
		Str("network", s.listen.Network).
		Str("address", ln.Addr().String()).
		Msg("appservice listener started")

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if serveErr := server.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.log.Error().Err(serveErr).Msg("appservice HTTP listener stopped unexpectedly")
			s.mu.Lock()
			s.listenerReady = false
			s.lastErr = serveErr.Error()
			s.mu.Unlock()
		}
	}()
	return nil
}

// Stop shuts down the appservice HTTP listener and removes a Unix socket.
func (s *Service) Stop() {
	s.mu.Lock()
	server := s.server
	s.server = nil
	s.listenerReady = false
	path := ""
	if s.listen.Network == "unix" {
		path = s.listen.UnixPath
	}
	s.mu.Unlock()
	if server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = server.Shutdown(ctx)
		cancel()
	}
	s.wg.Wait()
	if path != "" {
		_ = os.Remove(path)
	}
}

// Address returns the bound listener address, useful for tests and diagnostics.
func (s *Service) Address() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.listen.Address
}

// Status returns a safe snapshot for health endpoints.
func (s *Service) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return Status{
		RegistrationLoaded: s.reg != nil,
		ListenerReady:      s.listenerReady,
		Connected:          s.connectedAtomic.Load(),
		LastError:          s.lastErr,
	}
}

// SetConnected records whether the Matrix client is currently connected.
func (s *Service) SetConnected(connected bool) {
	s.connectedAtomic.Store(connected)
}

// Registration returns the loaded registration.
func (s *Service) Registration() *mautrixas.Registration { return s.reg }

// AppService returns the underlying mautrix appservice.
func (s *Service) AppService() *mautrixas.AppService { return s.as }

// BotUserID is the sender_localpart/bot MXID owned by this appservice.
func (s *Service) BotUserID() id.UserID { return s.cfg.BotUserID }

// RegistrationURL is the URL advertised to the homeserver.
func (s *Service) RegistrationURL() string { return s.reg.URL }

// EnsureBotRegistered makes sure the appservice sender account exists. Tuwunel
// creates sender_localpart immediately, while this also keeps other
// homeservers happy and tolerates M_USER_IN_USE.
func (s *Service) EnsureBotRegistered(ctx context.Context) error {
	intent := s.as.BotIntent()
	if intent == nil {
		return errors.New("could not create appservice bot intent")
	}
	if err := intent.EnsureRegistered(ctx); err != nil {
		return fmt.Errorf("ensure appservice bot registered: %w", err)
	}
	return nil
}

// NewClient creates the bot client authenticated with the appservice token.
// The caller owns the returned client and configures crypto/sync handlers.
func (s *Service) NewClient(timeout time.Duration) *mautrix.Client {
	cli := s.as.NewMautrixClient(s.cfg.BotUserID)
	cli.Syncer = mautrix.NewDefaultSyncer()
	cli.Store = mautrix.NewMemorySyncStore()
	cli.Log = s.log.With().Str("as_user_id", string(s.cfg.BotUserID)).Logger()
	cli.UserAgent = mautrix.DefaultUserAgent
	cli.DefaultHTTPRetries = 4
	if cli.Client != nil {
		httpClient := *cli.Client
		if timeout > 0 {
			httpClient.Timeout = timeout
		}
		cli.Client = &httpClient
	}
	return cli
}

// AppserviceLoginRequest builds the m.login.application_service request used
// to create or reuse the bot's E2EE device.
func (s *Service) AppserviceLoginRequest(deviceID id.DeviceID, displayName string) *mautrix.ReqLogin {
	return &mautrix.ReqLogin{
		Type: mautrix.AuthTypeAppservice,
		Identifier: mautrix.UserIdentifier{
			Type: mautrix.IdentifierTypeUser,
			User: string(s.cfg.BotUserID),
		},
		DeviceID:                 deviceID,
		InitialDeviceDisplayName: displayName,
		StoreCredentials:         true,
	}
}

// ReloginDevice replaces a rejected device-scoped access token with a fresh
// appservice login for the same device, using the static as_token.
func (s *Service) ReloginDevice(ctx context.Context, cli *mautrix.Client, deviceID id.DeviceID, displayName string) error {
	if cli == nil {
		return errors.New("matrix client is nil")
	}
	cli.AccessToken = s.reg.AppToken
	cli.SetAppServiceUserID = true
	cli.DeviceID = deviceID
	_, err := cli.Login(ctx, s.AppserviceLoginRequest(deviceID, displayName))
	if err != nil {
		return fmt.Errorf("appservice device login: %w", err)
	}
	if cli.UserID != s.cfg.BotUserID {
		return fmt.Errorf("appservice login returned user %s, expected %s", cli.UserID, s.cfg.BotUserID)
	}
	if cli.DeviceID != deviceID {
		return fmt.Errorf("appservice login returned device %s, expected %s", cli.DeviceID, deviceID)
	}
	return nil
}

// handleTransaction authenticates and (in transactions mode) synchronously
// processes homeserver pushes before acknowledging them. In sync mode no
// handler is installed and events are processed exactly once through /sync.
func (s *Service) handleTransaction(w http.ResponseWriter, r *http.Request) {
	if !s.as.CheckServerToken(w, r) {
		return
	}
	txnID := r.PathValue("txnID")
	if txnID == "" {
		mautrix.MInvalidParam.WithMessage("Missing transaction ID").Write(w)
		return
	}
	defer r.Body.Close()
	if s.txnCache.IsProcessed(txnID) {
		exhttp.WriteEmptyJSONResponse(w, http.StatusOK)
		s.log.Debug().Str("transaction_id", txnID).Msg("ignoring duplicate appservice transaction")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxTransactionBytes+1))
	if err != nil || len(body) == 0 {
		mautrix.MNotJSON.WithMessage("Failed to read transaction body").Write(w)
		return
	}
	if len(body) > maxTransactionBytes {
		mautrix.MBadJSON.WithMessage("Transaction body is too large").Write(w)
		return
	}
	var txn mautrixas.Transaction
	if err := json.Unmarshal(body, &txn); err != nil {
		mautrix.MBadJSON.WithMessage("Invalid transaction JSON").Write(w)
		return
	}
	if handler := s.transactionHandler(); handler != nil {
		s.mu.RLock()
		ctx := s.ctx
		s.mu.RUnlock()
		if ctx == nil {
			ctx = r.Context()
		}
		ctx = s.log.WithContext(ctx)
		if err := handler(ctx, &txn); err != nil {
			s.log.Error().Err(err).Str("transaction_id", txnID).Msg("failed to process appservice transaction")
			mautrix.MUnknown.WithMessage("Failed to process transaction").Write(w)
			return
		}
	}
	s.txnCache.MarkProcessed(txnID)
	s.log.Debug().
		Str("transaction_id", txnID).
		Int("events", len(txn.Events)).
		Bool("processed", s.transactionHandler() != nil).
		Msg("acknowledged appservice transaction")
	exhttp.WriteEmptyJSONResponse(w, http.StatusOK)
}
