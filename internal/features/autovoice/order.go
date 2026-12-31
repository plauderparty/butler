// SPDX-License-Identifier: GPL-3.0-or-later

package autovoice

import (
	"errors"
	"sort"
	"strings"

	"maunium.net/go/mautrix/id"

	"github.com/plauderparty/butler/internal/framework"
)

const orderAlphabet = "0123456789abcdefghijklmnopqrstuvwxyz"

type orderedChild struct {
	ID    id.RoomID
	Order string
}

func sortedChildren(children []framework.Child) []orderedChild {
	out := make([]orderedChild, 0, len(children))
	for _, child := range children {
		out = append(out, orderedChild{ID: child.RoomID, Order: child.Order})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Order == out[j].Order {
			return out[i].ID < out[j].ID
		}
		if out[i].Order == "" {
			return false
		}
		if out[j].Order == "" {
			return true
		}
		return out[i].Order < out[j].Order
	})
	return out
}

// orderBetween returns a lexicographic key strictly between lower and upper.
// An empty bound means unbounded. Empty is never returned as a valid key.
func orderBetween(lower, upper string) (string, error) {
	if lower == "" && upper == "" {
		return "m", nil
	}
	if upper == "" {
		return lower + "m", nil
	}
	if lower == "" {
		if upper[0] > orderAlphabet[0] {
			return string(orderAlphabet[0]), nil
		}
		if len(upper) > 1 {
			return string(orderAlphabet[0]), nil
		}
		return "", errors.New("there is no order key before the first possible key")
	}
	if lower >= upper {
		return "", errors.New("order bounds are not increasing")
	}
	i := 0
	for i < len(lower) && i < len(upper) && lower[i] == upper[i] {
		i++
	}
	if i == len(lower) {
		// lower is a prefix of upper. Extending lower by the minimum
		// character stays below upper unless upper is the immediate
		// successor of lower.
		if len(upper) == len(lower)+1 && upper[i] == orderAlphabet[0] {
			return "", errors.New("there is no order key between the adjacent values")
		}
		return lower + string(orderAlphabet[0]), nil
	}
	lo := strings.IndexByte(orderAlphabet, lower[i])
	hi := strings.IndexByte(orderAlphabet, upper[i])
	if lo < 0 || hi < 0 || lo >= hi {
		return "", errors.New("order values contain unsupported characters")
	}
	if hi-lo > 1 {
		return lower[:i] + string(orderAlphabet[(lo+hi)/2]), nil
	}
	return lower + string(orderAlphabet[0]), nil
}

// orderForPosition computes an order key before/after an existing child, or
// at the first position among managed children. position is "first", "before"
// or "after"; relative is required for before/after.
func orderForPosition(children []framework.Child, managed map[id.RoomID]bool, moving id.RoomID, position string, relative id.RoomID) (string, error) {
	sorted := sortedChildren(children)
	filtered := sorted[:0]
	for _, child := range sorted {
		if child.ID != moving {
			filtered = append(filtered, child)
		}
	}
	sorted = filtered
	index := len(sorted)
	switch position {
	case "first":
		for i, child := range sorted {
			if managed[child.ID] {
				index = i
				break
			}
		}
	case "before", "after":
		found := -1
		for i, child := range sorted {
			if child.ID == relative {
				found = i
				break
			}
		}
		if found < 0 {
			return "", errors.New("the relative voice channel is not in the destination subspace")
		}
		index = found
		if position == "after" {
			index++
		}
	default:
		return "", errors.New("position must be first, before or after")
	}
	lower, upper := "", ""
	if index > 0 {
		lower = sorted[index-1].Order
	}
	if index < len(sorted) {
		upper = sorted[index].Order
	}
	return orderBetween(lower, upper)
}
