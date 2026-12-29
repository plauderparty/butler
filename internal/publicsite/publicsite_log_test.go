package publicsite

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestWaitingForMatrixStartupIsNotLoggedAsWarning(t *testing.T) {
	var logs bytes.Buffer
	svc := &Service{log: zerolog.New(&logs)}
	if err := svc.fail(ErrWaitingForMatrix); err == nil {
		t.Fatal("waiting condition must still fail closed")
	}
	if strings.Contains(logs.String(), `"level":"warn"`) {
		t.Fatalf("expected startup wait not to warn: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "public directory refresh deferred") {
		t.Fatalf("expected debug deferral log: %s", logs.String())
	}
	svc.mu.RLock()
	snap := svc.snap
	svc.mu.RUnlock()
	if snap == nil || snap.Available {
		t.Fatalf("snapshot must fail closed while waiting: %+v", snap)
	}
}

func TestRealDirectoryFailureIsLoggedAsWarning(t *testing.T) {
	var logs bytes.Buffer
	svc := &Service{log: zerolog.New(&logs)}
	if err := svc.fail(errors.New("provider failed")); err == nil {
		t.Fatal("expected failure")
	}
	if !strings.Contains(logs.String(), `"level":"warn"`) {
		t.Fatalf("expected warning for real failure: %s", logs.String())
	}
}
