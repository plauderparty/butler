package matrix

import (
	"bytes"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestCryptoLoggerFiltersDuplicateHelperDecryptWarnings(t *testing.T) {
	var logs bytes.Buffer
	log := filterCryptoLogger(zerolog.New(&logs).Level(zerolog.DebugLevel)).With().Str("component", "crypto").Logger()
	log.Warn().Msg("Failed to decrypt event")
	log.Warn().Msg("Other crypto warning")
	out := logs.String()
	if strings.Contains(out, "Failed to decrypt event") {
		t.Fatalf("duplicate cryptohelper decrypt warning was not filtered: %s", out)
	}
	if !strings.Contains(out, "Other crypto warning") {
		t.Fatalf("unrelated crypto warning was dropped: %s", out)
	}
}
