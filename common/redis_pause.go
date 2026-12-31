package common

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"time"

	"github.com/go-redis/redis/v8"
)

// A Redis that accepts connections and does not answer costs every call its
// timeouts, and a request makes several calls one after the other. So after a
// call that timed out, the calls that have a fallback (the database, the
// counters in memory) use it at once for redisPauseTime; then one of them asks
// Redis again, while the others keep using the fallback for as long as that
// call can take. Calls without a fallback always go to Redis.
const (
	redisPauseTime = 5 * time.Second
	redisProbeTime = 3 * time.Second
)

// ErrRedisPaused is the error of a call that was not sent because an earlier
// one timed out.
var ErrRedisPaused = errors.New("Redis did not answer in time and is not asked for a few seconds")

type redisFallbackKey struct{}

// RedisWithFallback marks calls whose caller goes on without Redis when they
// fail. Do not use it to invalidate something: the stale entry would be served
// when Redis is back.
func RedisWithFallback(ctx context.Context) context.Context {
	return context.WithValue(ctx, redisFallbackKey{}, true)
}

// redisPause is a redis.Hook. The zero value lets every call through.
type redisPause struct {
	since atomic.Int64 // when the last call timed out, unix nanoseconds; 0 when none did
	until atomic.Int64 // when calls with a fallback are let through again
}

// serverRedisPause is that of RDB as InitRedisClient opened it.
var serverRedisPause redisPause

// RedisPaused reports whether Redis did not answer in time lately. A call
// without a fallback should then not hold up a client.
func RedisPaused() bool {
	return serverRedisPause.until.Load() != 0
}

func (p *redisPause) allow(ctx context.Context) error {
	until := p.until.Load()
	if until == 0 || ctx.Value(redisFallbackKey{}) == nil {
		return nil
	}
	now := time.Now().UnixNano()
	if now >= until && p.until.CompareAndSwap(until, now+int64(redisProbeTime)) {
		return nil
	}
	return ErrRedisPaused
}

func (p *redisPause) observe(err error) {
	now := time.Now().UnixNano()
	switch {
	case errors.Is(err, ErrRedisPaused):
	case redisTimedOut(err):
		if p.until.Swap(now+int64(redisPauseTime)) == 0 {
			SysError(LogText("Redis did not answer in time, the database and memory are used instead where possible until it does: %v", err))
		}
		p.since.Store(now)
	default:
		// Also an error Redis answered with shows that it answers. An answer
		// right after a timeout says little: the call may have started before.
		if since := p.since.Load(); since != 0 && now-since >= int64(redisPauseTime) && p.until.Swap(0) != 0 {
			SysLog(LogText("Redis answers again"))
		}
	}
}

func redisTimedOut(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var netErr net.Error
	// go-redis does not export the error of a full connection pool.
	return errors.As(err, &netErr) && netErr.Timeout() || err.Error() == "redis: connection pool timeout"
}

func (p *redisPause) BeforeProcess(ctx context.Context, _ redis.Cmder) (context.Context, error) {
	return ctx, p.allow(ctx)
}

func (p *redisPause) AfterProcess(_ context.Context, cmd redis.Cmder) error {
	p.observe(cmd.Err())
	return nil
}

func (p *redisPause) BeforeProcessPipeline(ctx context.Context, _ []redis.Cmder) (context.Context, error) {
	return ctx, p.allow(ctx)
}

func (p *redisPause) AfterProcessPipeline(_ context.Context, cmds []redis.Cmder) error {
	for _, cmd := range cmds {
		if err := cmd.Err(); err != nil && !errors.Is(err, redis.Nil) {
			p.observe(err)
			return nil
		}
	}
	p.observe(nil)
	return nil
}
