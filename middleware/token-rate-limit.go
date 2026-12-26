package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
)

const tokenRateLimitMark = "TK"

// redisSlidingWindowScript admits a request while fewer than ARGV[1] were
// admitted in the last ARGV[2] milliseconds, and records it. The list holds
// the time of each admitted request, newest first, on the clock of Redis, so
// all nodes share one window. A rejected request is not recorded: retrying
// early does not push the next free slot back. It replies {admitted, seconds
// until a slot is free}.
//
// Unlike redisFixedWindowScript there is no burst of twice the limit at a
// window boundary. An owner who sets "1 request per minute" gets just that.
const redisSlidingWindowScript = `
local max, window = tonumber(ARGV[1]), tonumber(ARGV[2])
local time = redis.call('TIME')
local now = tonumber(time[1]) * 1000 + math.floor(tonumber(time[2]) / 1000)
local oldest = redis.call('LINDEX', KEYS[1], -1)
while oldest and now - tonumber(oldest) >= window do
  redis.call('RPOP', KEYS[1])
  oldest = redis.call('LINDEX', KEYS[1], -1)
end
local count = redis.call('LLEN', KEYS[1])
if count >= max then
  local freeing = tonumber(redis.call('LINDEX', KEYS[1], max - 1))
  return {0, math.max(math.ceil((freeing + window - now) / 1000), 1)}
end
redis.call('LPUSH', KEYS[1], now)
redis.call('PEXPIRE', KEYS[1], window)
return {1, 0}
`

// tokenMemoryRateLimiter counts tokens on a node without Redis, and while
// Redis fails. It is apart from inMemoryRateLimiter, which forgets a key that
// was idle for a time shorter than a token's window may be.
var tokenMemoryRateLimiter common.InMemoryRateLimiter

// TokenRateLimit enforces the rate limit the owner of an API key set on it
// (model.Token.RateLimitCount). It runs after TokenAuth on the routes that
// submit a model request, before a channel is chosen, and counts every
// request it admits, also one that fails later. Reads (model lists, balance,
// task results) and the console's playground do not count.
func TokenRateLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		count := common.GetContextKeyInt(c, constant.ContextKeyTokenRateLimitCount)
		minutes := common.GetContextKeyInt(c, constant.ContextKeyTokenRateLimitMinutes)
		if count <= 0 || minutes <= 0 {
			c.Next()
			return
		}
		admitted, retryAfter, err := takeTokenRateLimit(c, count, time.Duration(minutes)*time.Minute)
		if err != nil {
			logger.LogError(c.Request.Context(), common.LogText("rate limit check failed (mark=%s): %v", tokenRateLimitMark, err))
			abortWithOpenAiMessage(c, http.StatusInternalServerError, "rate_limit_check_failed")
			return
		}
		if !admitted {
			c.Header("Retry-After", strconv.FormatInt(retryAfter, 10))
			abortWithOpenAiMessage(c, http.StatusTooManyRequests, i18n.T(c, i18n.MsgTokenRateLimitReached, map[string]any{
				"Minutes": minutes, "Max": count, "Seconds": retryAfter,
			}))
			return
		}
		c.Next()
	}
}

// takeTokenRateLimit counts one request of the token in Redis, or in memory
// without Redis and, unless RATE_LIMIT_REDIS_FAILURE=reject, while it fails.
// For a rejected request it reports the seconds until the token has room.
func takeTokenRateLimit(c *gin.Context, count int, window time.Duration) (bool, int64, error) {
	tokenID := c.GetInt("token_id")
	if common.RedisEnabled {
		admitted, retryAfter, err := redisSlidingWindowTake(c.Request.Context(), fmt.Sprintf("%s:token:%d", redisRateLimitNamespace, tokenID), count, window)
		if err == nil {
			return admitted, retryAfter, nil
		}
		if redisRateLimitRefused(err) {
			return false, 0, err
		}
		logRedisRateLimitFallback(c, tokenRateLimitMark, err)
	}
	tokenMemoryRateLimiter.Init(model.MaxTokenRateLimitMinutes * time.Minute)
	admitted, retryAfter := tokenMemoryRateLimiter.RequestWithRetryAfter(strconv.Itoa(tokenID), count, int64(window/time.Second))
	return admitted, retryAfter, nil
}

// redisSlidingWindowTake runs redisSlidingWindowScript. As in
// redisFixedWindowTake, a client that closes its side of the connection does
// not escape the count.
func redisSlidingWindowTake(ctx context.Context, key string, count int, window time.Duration) (bool, int64, error) {
	if common.RDB == nil {
		return false, 0, errors.New("Redis client is not initialized")
	}
	values, err := common.RDB.Eval(redisRateLimitContext(ctx), redisSlidingWindowScript, []string{key}, count, window.Milliseconds()).Slice()
	if err != nil {
		return false, 0, err
	}
	if len(values) != 2 {
		return false, 0, fmt.Errorf("unexpected Redis rate limit reply length %d", len(values))
	}
	admitted, err := redisReplyInteger(values[0])
	if err != nil {
		return false, 0, err
	}
	retryAfter, err := redisReplyInteger(values[1])
	return admitted == 1, retryAfter, err
}
