package lock

import "time"

const (
	keyPrefix   = "lock:rollout:"
	opTimeout   = 2 * time.Second
	tokenBytes  = 16
	valueFormat = "%s:%s"
)

const renewScript = `
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
return 0`

const releaseScript = `
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0`
