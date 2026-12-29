// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"net/url"
	"testing"

	"github.com/plauderparty/butler/internal/publicsite"
)

func TestParsePageQuery(t *testing.T) {
	tests := []struct {
		name      string
		query     url.Values
		total     int
		wantPage  int
		wantValid bool
	}{
		{"missing", nil, 0, 1, true},
		{"missing with items", url.Values{}, 45, 1, true},
		{"explicit first page", url.Values{"page": {"1"}}, 45, 1, true},
		{"second page", url.Values{"page": {"2"}}, 45, 2, true},
		{"last page", url.Values{"page": {"3"}}, 45, 3, true},
		{"out of range", url.Values{"page": {"4"}}, 45, 0, false},
		{"zero", url.Values{"page": {"0"}}, 45, 0, false},
		{"negative", url.Values{"page": {"-1"}}, 45, 0, false},
		{"leading zero", url.Values{"page": {"02"}}, 45, 0, false},
		{"plus sign", url.Values{"page": {"+2"}}, 45, 0, false},
		{"empty value", url.Values{"page": {""}}, 45, 0, false},
		{"text", url.Values{"page": {"two"}}, 45, 0, false},
		{"duplicate", url.Values{"page": {"2", "3"}}, 45, 0, false},
		{"overflow", url.Values{"page": {"999999999999999999999999"}}, 45, 0, false},
		{"no items second page", url.Values{"page": {"2"}}, 0, 0, false},
		{"page one with no items", url.Values{"page": {"1"}}, 0, 1, true},
		{"exactly one page boundary", url.Values{"page": {"2"}}, entriesPerPage, 0, false},
		{"one item over boundary", url.Values{"page": {"2"}}, entriesPerPage + 1, 2, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			page, ok := parsePageQuery(tc.query, tc.total)
			if ok != tc.wantValid || page != tc.wantPage {
				t.Fatalf("parsePageQuery(%v, %d) = (%d, %v), want (%d, %v)", tc.query, tc.total, page, ok, tc.wantPage, tc.wantValid)
			}
		})
	}
}

func TestPageEntries(t *testing.T) {
	entries := make([]*publicsite.Entry, 45)
	for i := range entries {
		entries[i] = &publicsite.Entry{Name: string(rune('A' + i%26))}
	}
	if got := pageEntries(entries, 1); len(got) != 20 || got[0] != entries[0] {
		t.Fatalf("page 1 = %d entries", len(got))
	}
	if got := pageEntries(entries, 3); len(got) != 5 || got[0] != entries[40] {
		t.Fatalf("page 3 = %d entries", len(got))
	}
	if got := pageEntries(entries, 4); got != nil {
		t.Fatalf("page 4 = %v, want nil", got)
	}
	if got := pageEntries(nil, 1); got != nil {
		t.Fatalf("empty entries = %v, want nil", got)
	}
	if got := pageEntries(entries, 0); got != nil {
		t.Fatalf("page 0 = %v, want nil", got)
	}
}

func TestPaginationItems(t *testing.T) {
	short := paginationItems(2, 5)
	if len(short) != 5 || short[0].Number != 1 || !short[1].Current || short[2].Current || short[4].Number != 5 {
		t.Fatalf("short pagination = %+v", short)
	}
	middle := paginationItems(5, 10)
	want := []int{1, 0, 4, 5, 6, 0, 10} // 0 marks an ellipsis
	if len(middle) != len(want) {
		t.Fatalf("middle pagination = %+v", middle)
	}
	for i, item := range middle {
		if want[i] == 0 {
			if !item.Ellipsis {
				t.Fatalf("item %d = %+v, want ellipsis", i, item)
			}
			continue
		}
		if item.Number != want[i] || item.Ellipsis {
			t.Fatalf("item %d = %+v, want %d", i, item, want[i])
		}
	}
	first := paginationItems(1, 10)
	if len(first) != 4 || first[0].Number != 1 || !first[0].Current ||
		first[1].Number != 2 || !first[2].Ellipsis || first[3].Number != 10 || first[3].Ellipsis {
		// 1,2,ellipsis,10
		t.Fatalf("first pagination = %+v", first)
	}
	last := paginationItems(10, 10)
	if len(last) != 4 || !last[1].Ellipsis || last[2].Number != 9 || last[3].Number != 10 || !last[3].Current {
		t.Fatalf("last pagination = %+v", last)
	}
	if got := paginationItems(1, 0); got != nil {
		t.Fatalf("empty pagination = %+v", got)
	}
}

func TestBuildPaginationURLs(t *testing.T) {
	view := buildPagination(localeEnglish, "/communities", 2, 45)
	if !view.Show || view.Current != 2 || view.TotalPages != 3 || view.TotalItems != 45 {
		t.Fatalf("pagination = %+v", view)
	}
	if view.PrevURL != "/en/communities" {
		t.Errorf("prev URL = %q", view.PrevURL)
	}
	if view.NextURL != "/en/communities?page=3" {
		t.Errorf("next URL = %q", view.NextURL)
	}
	for _, item := range view.Pages {
		if item.Ellipsis {
			continue
		}
		want := listPageURL(localeEnglish, "/communities", item.Number)
		if item.URL != want {
			t.Errorf("page %d URL = %q, want %q", item.Number, item.URL, want)
		}
	}
	single := buildPagination(localeGerman, "/rooms", 1, 20)
	if single.Show {
		t.Fatalf("single page pagination shown: %+v", single)
	}
	last := buildPagination(localeGerman, "/rooms", 3, 45)
	if last.NextURL != "" || last.PrevURL != "/de/rooms?page=2" {
		t.Fatalf("last page links = %q / %q", last.PrevURL, last.NextURL)
	}
}
