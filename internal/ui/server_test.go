// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"bytes"
	"testing"

	"github.com/rs/zerolog"
)

func TestTemplatesParse(t *testing.T) {
	server, err := NewServer(nil, nil, NewRegistry(), "test", zerolog.Nop())
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	if server.tmpl.Lookup("base") == nil {
		t.Fatal("base template missing")
	}
	for _, name := range []string{"home", "community", "room", "plugin", "notfound"} {
		if server.tmpl.Lookup(name) == nil {
			t.Errorf("template %s missing", name)
		}
	}
}

func TestRendersPageWithLayout(t *testing.T) {
	server, err := NewServer(nil, nil, NewRegistry(), "test", zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	data := pageData{Title: "Test · Butler", Description: "Test", Status: Status{Version: "test"}}
	body, err := server.render(data, "notfound")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !bytes.Contains(body, []byte("<!doctype html>")) || !bytes.Contains(body, []byte("Not found")) {
		t.Fatalf("unexpected page: %s", body[:min(200, len(body))])
	}
}

func TestPageRegistryGate(t *testing.T) {
	registry := NewRegistry()
	enabled := false
	registry.SetGate(func(string) bool { return enabled })
	registry.Register(Page{Plugin: "p", Slug: "", Title: "Page"})
	if _, ok := registry.Find("p", ""); ok {
		t.Fatal("disabled plugin page must not resolve")
	}
	if len(registry.Pages()) != 0 {
		t.Fatal("disabled plugin page must not be navigable")
	}
	enabled = true
	if _, ok := registry.Find("p", ""); !ok {
		t.Fatal("enabled plugin page should resolve")
	}
}
