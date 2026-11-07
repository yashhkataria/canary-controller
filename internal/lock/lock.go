package lock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

func New(rdb redis.Cmdable, replicaID string, ttl time.Duration) *Client {
	return &Client{
		rdb:       rdb,
		replicaID: replicaID,
		ttl:       ttl,
		renew:     redis.NewScript(renewScript),
		release:   redis.NewScript(releaseScript),
	}
}

func Key(rolloutID string) string {
	return keyPrefix + rolloutID
}

func (c *Client) TTL() time.Duration {
	return c.ttl
}

func (c *Client) Acquire(ctx context.Context, key string) (*Lock, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()

	value, err := c.newValue()
	if err != nil {
		return nil, err
	}
	ok, err := c.rdb.SetNX(ctx, key, value, c.ttl).Result()
	if err != nil {
		return nil, fmt.Errorf("acquire %s: %w", key, err)
	}
	if !ok {
		return nil, nil
	}
	return &Lock{client: c, key: key, value: value}, nil
}

func (c *Client) Holder(ctx context.Context, key string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	v, err := c.rdb.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return v, err
}

func (l *Lock) Key() string   { return l.key }
func (l *Lock) Value() string { return l.value }

func (l *Lock) Renew(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	n, err := l.client.renew.Run(ctx, l.client.rdb, []string{l.key}, l.value, l.client.ttl.Milliseconds()).Int()
	if err != nil {
		return false, fmt.Errorf("renew %s: %w", l.key, err)
	}
	return n == 1, nil
}

func (l *Lock) Release(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	n, err := l.client.release.Run(ctx, l.client.rdb, []string{l.key}, l.value).Int()
	if err != nil {
		return false, fmt.Errorf("release %s: %w", l.key, err)
	}
	return n == 1, nil
}

func (c *Client) newValue() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("lock token: %w", err)
	}
	return fmt.Sprintf(valueFormat, c.replicaID, hex.EncodeToString(b)), nil
}
