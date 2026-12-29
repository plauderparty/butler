// SPDX-License-Identifier: GPL-3.0-or-later

package ui

import (
	"fmt"
	"net/url"
	"strconv"

	"github.com/plauderparty/butler/internal/publicsite"
)

// entriesPerPage is the fixed public list page size. Keeping it fixed avoids
// unbounded query-controlled rendering and follows the PocketBase list
// convention of a 1-based "page" parameter.
const entriesPerPage = 20

type paginationItem struct {
	Number   int
	URL      string
	Current  bool
	Ellipsis bool
}

// paginationView is the precomputed, locale-aware pagination structure handed
// to templates. Templates never construct page URLs or decide ellipsis rules.
type paginationView struct {
	Show       bool
	Current    int
	TotalPages int
	TotalItems int
	PrevURL    string
	NextURL    string
	Pages      []paginationItem
}

func pageCount(totalItems int) int {
	if totalItems <= 0 {
		return 0
	}
	return (totalItems + entriesPerPage - 1) / entriesPerPage
}

// parsePageQuery strictly validates the "page" query parameter. Missing means
// page 1. Ambiguous, non-canonical, overflowing or out-of-range values are
// invalid and produce a 404 rather than silently clamping.
func parsePageQuery(values url.Values, totalItems int) (int, bool) {
	page := 1
	if rawValues, present := values["page"]; present {
		if len(rawValues) != 1 {
			return 0, false
		}
		raw := rawValues[0]
		if raw == "" {
			return 0, false
		}
		for _, char := range raw {
			if char < '0' || char > '9' {
				return 0, false
			}
		}
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || strconv.Itoa(parsed) != raw {
			return 0, false
		}
		page = parsed
	}
	if page > 1 && page > pageCount(totalItems) {
		return 0, false
	}
	return page, true
}

// pageEntries returns the entries belonging to a validated page. It never
// panics for an empty list or a page at the boundary.
func pageEntries(entries []*publicsite.Entry, page int) []*publicsite.Entry {
	if page < 1 || len(entries) == 0 {
		return nil
	}
	start := (page - 1) * entriesPerPage
	if start < 0 || start >= len(entries) {
		return nil
	}
	end := start + entriesPerPage
	if end > len(entries) {
		end = len(entries)
	}
	return entries[start:end]
}

func pageQuery(page int) string {
	if page <= 1 {
		return ""
	}
	return fmt.Sprintf("page=%d", page)
}

func listPageURL(loc locale, path string, page int) string {
	if page <= 1 {
		return URL(loc, path)
	}
	return URL(loc, fmt.Sprintf("%s?page=%d", path, page))
}

func paginationItems(current, total int) []paginationItem {
	if total <= 0 {
		return nil
	}
	if total <= 7 {
		items := make([]paginationItem, 0, total)
		for n := 1; n <= total; n++ {
			items = append(items, paginationItem{Number: n, Current: n == current})
		}
		return items
	}
	marks := map[int]bool{1: true, total: true, current: true}
	for delta := -1; delta <= 1; delta++ {
		mark := current + delta
		if mark > 1 && mark < total {
			marks[mark] = true
		}
	}
	numbers := make([]int, 0, len(marks))
	for n := 1; n <= total; n++ {
		if marks[n] {
			numbers = append(numbers, n)
		}
	}
	items := make([]paginationItem, 0, len(numbers)+2)
	for index, n := range numbers {
		if index > 0 && n-numbers[index-1] > 1 {
			items = append(items, paginationItem{Ellipsis: true})
		}
		items = append(items, paginationItem{Number: n, Current: n == current})
	}
	return items
}

func buildPagination(loc locale, basePath string, current, totalItems int) paginationView {
	totalPages := pageCount(totalItems)
	view := paginationView{
		Show:       totalPages > 1,
		Current:    current,
		TotalPages: totalPages,
		TotalItems: totalItems,
	}
	if !view.Show {
		return view
	}
	if current > 1 {
		view.PrevURL = listPageURL(loc, basePath, current-1)
	}
	if current < totalPages {
		view.NextURL = listPageURL(loc, basePath, current+1)
	}
	for _, item := range paginationItems(current, totalPages) {
		if !item.Ellipsis {
			item.URL = listPageURL(loc, basePath, item.Number)
		}
		view.Pages = append(view.Pages, item)
	}
	return view
}
