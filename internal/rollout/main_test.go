package rollout

import (
	"context"
	"flag"
	"log"
	"os"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"
)

const redisImage = "redis:8.8.3"

var redisURL string

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		os.Exit(m.Run())
	}
	ctx := context.Background()
	c, err := tcredis.Run(ctx, redisImage)
	if err != nil {
		log.Fatalf("start redis container: %v", err)
	}
	if redisURL, err = c.ConnectionString(ctx); err != nil {
		log.Fatalf("redis connection string: %v", err)
	}
	code := m.Run()
	if err := testcontainers.TerminateContainer(c); err != nil {
		log.Printf("terminate redis container: %v", err)
	}
	os.Exit(code)
}

func newRedisClient(t *testing.T) *redis.Client {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: needs Docker")
	}
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Fatalf("parse redis url: %v", err)
	}
	rdb := redis.NewClient(opts)
	t.Cleanup(func() { _ = rdb.Close() })
	return rdb
}
