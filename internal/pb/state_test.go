// SPDX-License-Identifier: GPL-3.0-or-later

package pb_test

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"

	"github.com/plauderparty/butler/internal/pb"

	_ "github.com/plauderparty/butler/migrations"
)

func newStateTestApp(t *testing.T) *tests.TestApp {
	t.Helper()
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatalf("test app: %v", err)
	}
	t.Cleanup(app.Cleanup)
	return app
}

func TestStateRoundTripsJSONLikeStrings(t *testing.T) {
	app := newStateTestApp(t)
	values := []string{
		"1",
		"-2",
		"true",
		"false",
		"null",
		"[1,2]",
		`{"a":1}`,
		`"quoted"`,
		"",
		"s42",
	}
	for i, want := range values {
		key := "test.string." + string(rune('a'+i))
		if err := pb.SetState(app, key, want); err != nil {
			t.Fatalf("SetState(%q): %v", want, err)
		}
		var got string
		ok, err := pb.GetState(app, key, &got)
		if err != nil {
			t.Fatalf("GetState(%q): %v", want, err)
		}
		if !ok {
			t.Fatalf("GetState(%q) reported missing state", want)
		}
		if got != want {
			t.Fatalf("GetState(%q) = %q", want, got)
		}
	}
}

func TestGetStateReportsTypeMismatch(t *testing.T) {
	app := newStateTestApp(t)
	const key = "test.decode.mismatch"
	if err := pb.SetState(app, key, 123); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	var got string
	ok, err := pb.GetState(app, key, &got)
	if !ok {
		t.Fatal("GetState reported missing state")
	}
	if err == nil {
		t.Fatal("GetState accepted a number for string state")
	}
}
