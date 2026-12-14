// SPDX-License-Identifier: GPL-3.0-or-later

package events

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestBusFiltersAndDelivers(t *testing.T) {
	bus := New(zerolog.Nop(), 16)
	bus.Start(context.Background(), 1)
	defer bus.Stop()

	var got atomic.Int32
	bus.Subscribe(Subscription{
		Plugin: "test",
		Kinds:  []Kind{KindMessage},
		Handler: func(context.Context, Event) error {
			got.Add(1)
			return nil
		},
	})
	bus.Publish(context.Background(), Event{Kind: KindMessage})
	bus.Publish(context.Background(), Event{Kind: KindState})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && got.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if got.Load() != 1 {
		t.Fatalf("delivered %d events, want 1", got.Load())
	}
}

func TestBusFilterCanRejectPluginEvent(t *testing.T) {
	bus := New(zerolog.Nop(), 4)
	bus.SetFilter(func(Subscription, Event) bool { return false })
	bus.Start(context.Background(), 1)
	defer bus.Stop()

	var got atomic.Int32
	bus.Subscribe(Subscription{
		Plugin: "blocked",
		Handler: func(context.Context, Event) error {
			got.Add(1)
			return nil
		},
	})
	bus.Publish(context.Background(), Event{Kind: KindMessage})
	time.Sleep(50 * time.Millisecond)
	if got.Load() != 0 {
		t.Fatal("filtered event was delivered")
	}
}
