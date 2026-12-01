package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/solace-esadnkaya/parkopticon-backend/internal/testutil"
)

func TestPostgresRateLimiterSharedAcrossInstances(t *testing.T) {
	db := testutil.OpenPostGIS(t)
	key := uuid.NewString() + ":auth"
	hash := sha256.Sum256([]byte(key))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM request_rate_limits WHERE key_hash = $1`, hex.EncodeToString(hash[:]))
	})
	instances := []postgresRateLimiter{{db: db}, {db: db}}
	var accepted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			allowed, retry, err := instances[i%len(instances)].allow(context.Background(), key, 5, time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			if allowed {
				accepted.Add(1)
			} else if retry <= 0 {
				t.Error("missing retry interval")
			}
		}(i)
	}
	wg.Wait()
	if got := accepted.Load(); got != 5 {
		t.Fatalf("accepted %d requests, want 5", got)
	}
	if _, err := db.Exec(`UPDATE request_rate_limits SET expires_at = CURRENT_TIMESTAMP - INTERVAL '1 second' WHERE key_hash = $1`, hex.EncodeToString(hash[:])); err != nil {
		t.Fatal(err)
	}
	allowed, _, err := instances[1].allow(context.Background(), key, 5, time.Minute)
	if err != nil || !allowed {
		t.Fatalf("expired window did not reset: allowed=%v err=%v", allowed, err)
	}
}
