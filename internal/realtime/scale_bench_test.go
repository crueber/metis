package realtime

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// BenchmarkHubPresence1000Clients measures 1,000-collaborator UpdatePresence fan-out
// on a single page topic with presence capping and coalescing active.
func BenchmarkHubPresence1000Clients(b *testing.B) {
	hub := NewHubWithOptions(HubOptions{
		PresenceBroadcastInterval: 500 * time.Millisecond,
	})
	defer hub.Close()

	const clients = 1000
	users := make([]UserRef, clients)
	blocks := make([]string, clients)
	for i := 0; i < clients; i++ {
		users[i] = UserRef{
			ID:   fmt.Sprintf("user-%04d", i),
			Name: fmt.Sprintf("User %04d", i),
		}
		blocks[i] = fmt.Sprintf("blk-%03d", i%50)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		u := users[i%clients]
		hub.UpdatePresence("ws-scale", "page:big-doc", u, blocks[i%clients])
	}
	b.StopTimer()
}

// BenchmarkWatchNotifyDebounce10k exercises 10,000-user watch notification cooldown gating
// across hot pages under parallel contention.
func BenchmarkWatchNotifyDebounce10k(b *testing.B) {
	broker := NewInProcessBroker()
	hub := NewHubWithOptions(HubOptions{
		Broker: broker,
	})
	defer hub.Close()

	ctx := context.Background()
	const numUsers = 10000
	const numPages = 200
	userIDs := make([]string, numUsers)
	pageIDs := make([]string, numPages)
	for i := 0; i < numUsers; i++ {
		userIDs[i] = fmt.Sprintf("watcher-%05d", i)
	}
	for i := 0; i < numPages; i++ {
		pageIDs[i] = fmt.Sprintf("page-%03d", i)
	}

	var mu sync.Mutex
	var idx uint64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			mu.Lock()
			n := idx
			idx++
			mu.Unlock()
			uid := userIDs[int(n%numUsers)]
			pid := pageIDs[int((n/numUsers)%numPages)]
			if _, err := hub.AllowWatchNotify(ctx, pid, uid, 30*time.Second); err != nil {
				b.Error(err)
			}
		}
	})
	b.StopTimer()
}
