package lock

import (
	"time"

	"github.com/redis/go-redis/v9"
)

type Client struct {
	rdb       redis.Cmdable
	replicaID string
	ttl       time.Duration
	renew     *redis.Script
	release   *redis.Script
}

type Lock struct {
	client *Client
	key    string
	value  string
}
