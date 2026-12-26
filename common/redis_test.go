package common

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRedisOptionTimeouts(t *testing.T) {
	type timeouts struct {
		dial, read, write, pool time.Duration
		retries                 int
	}
	for url, want := range map[string]timeouts{
		"redis://redis": {time.Second, time.Second, time.Second, 2 * time.Second, 1},
		"redis://redis:6379/0?dial_timeout=3s&read_timeout=4s&write_timeout=5s&pool_timeout=6s&max_retries=7": {3 * time.Second, 4 * time.Second, 5 * time.Second, 6 * time.Second, 7},
		// go-redis derives the other two from the read timeout.
		"redis://redis?read_timeout=5s": {dial: time.Second, read: 5 * time.Second, retries: 1},
	} {
		t.Setenv("REDIS_CONN_STRING", url)
		opt := ParseRedisOption()
		assert.Equal(t, want, timeouts{opt.DialTimeout, opt.ReadTimeout, opt.WriteTimeout, opt.PoolTimeout, opt.MaxRetries}, url)
	}
}

// silentRedis accepts connections; it answers every command with +OK, or not
// at all while silent.
func silentRedis(t *testing.T, silent func() bool) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				buffer := make([]byte, 4096)
				for {
					if _, err := conn.Read(buffer); err != nil {
						return
					}
					if !silent() {
						_, _ = conn.Write([]byte("+OK\r\n"))
					}
				}
			}()
		}
	}()
	return listener.Addr().String()
}

// After a call that timed out, calls with a fallback fail at once, calls
// without one still ask Redis, and one call finds out when Redis answers again.
func TestRedisPauseAfterTimeout(t *testing.T) {
	answers := make(chan bool, 1)
	answers <- false
	silent := func() bool {
		answer := <-answers
		answers <- answer
		return !answer
	}
	client := redis.NewClient(&redis.Options{Addr: silentRedis(t, silent), ReadTimeout: 50 * time.Millisecond, MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	pause := &redisPause{}
	client.AddHook(pause)
	ctx := context.Background()
	optional := RedisWithFallback(ctx)
	// elapse moves the pause into the past.
	elapse := func() {
		pause.since.Add(-int64(redisPauseTime))
		pause.until.Add(-int64(redisPauseTime))
	}

	err := client.Get(optional, "key").Err()
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRedisPaused, "the first call finds out")
	assert.ErrorIs(t, client.Get(optional, "key").Err(), ErrRedisPaused)
	pipe := client.Pipeline()
	pipe.Get(optional, "key")
	_, err = pipe.Exec(optional)
	assert.ErrorIs(t, err, ErrRedisPaused)
	assert.NotErrorIs(t, client.Get(ctx, "key").Err(), ErrRedisPaused, "a call without a fallback is always sent")

	elapse()
	assert.NotErrorIs(t, client.Get(optional, "key").Err(), ErrRedisPaused, "one call asks again")
	assert.ErrorIs(t, client.Get(optional, "key").Err(), ErrRedisPaused, "and Redis still did not answer")

	<-answers
	answers <- true
	assert.NoError(t, client.Get(ctx, "key").Err())
	assert.ErrorIs(t, client.Get(optional, "key").Err(), ErrRedisPaused, "an answer right after a timeout does not end the pause")
	elapse()
	assert.NoError(t, client.Get(optional, "key").Err())
	assert.NoError(t, client.Get(optional, "key").Err())
}
