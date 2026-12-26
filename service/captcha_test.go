package service

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useCaptchaStore makes the captcha code use store until the test ends. It
// leaves common.RedisEnabled and common.RDB alone: background goroutines that
// earlier tests started (asynchronous quota cache updates) read them.
func useCaptchaStore(t *testing.T, store captchaStore) {
	t.Helper()
	previous := captchaStoreForTest
	captchaStoreForTest = store
	t.Cleanup(func() { captchaStoreForTest = previous })
}

// useMemoryCaptchaStore swaps in an empty in-memory store whose clock the
// returned pointer controls.
func useMemoryCaptchaStore(t *testing.T, limit int) *time.Time {
	t.Helper()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	useCaptchaStore(t, newMemoryCaptchaStore(limit, func() time.Time { return now }))
	return &now
}

// useRedisCaptchaStore points the captcha store at a fresh miniredis.
func useRedisCaptchaStore(t *testing.T) *miniredis.Miniredis {
	t.Helper()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	useCaptchaStore(t, redisCaptchaStore{client: client})
	return server
}

// captchaStoreFixtures run a test against both stores. use returns a function
// that moves the store past CaptchaTTL.
var captchaStoreFixtures = []struct {
	name string
	use  func(t *testing.T) (expire func())
}{
	{"memory", func(t *testing.T) func() {
		now := useMemoryCaptchaStore(t, captchaMemoryMaxEntries)
		return func() { *now = now.Add(CaptchaTTL) }
	}},
	{"redis", func(t *testing.T) func() {
		server := useRedisCaptchaStore(t)
		return func() { server.FastForward(CaptchaTTL) }
	}},
}

func TestCaptchaCodesMixLettersAndDigits(t *testing.T) {
	code := regexp.MustCompile(`^[ACEHMPTWX235689]{6}$`)
	digits := regexp.MustCompile(`[0-9]`)
	drawn := map[rune]bool{}
	for seed := range uint64(2000) {
		text := newCaptchaCode(rand.New(rand.NewPCG(seed, 7)))
		require.Regexp(t, code, text)
		count := len(digits.FindAllString(text, -1))
		assert.True(t, count >= 1 && count <= 3, text)
		for _, char := range text {
			drawn[char] = true
		}
	}
	assert.Len(t, drawn, 15, "every character is drawn")
	for char := range drawn {
		for font := range captchaFonts {
			_, err := captchaGlyphMask(captchaGlyph{font: font, char: byte(char)})
			assert.NoError(t, err)
		}
	}
}

func TestNewCaptchaReturnsPNGAndKeepsTheAnswer(t *testing.T) {
	useMemoryCaptchaStore(t, captchaMemoryMaxEntries)
	previousRand := newCaptchaRand
	newCaptchaRand = func() *rand.Rand { return rand.New(rand.NewPCG(11, 13)) }
	t.Cleanup(func() { newCaptchaRand = previousRand })

	first, err := NewCaptcha()
	require.NoError(t, err)
	second, err := NewCaptcha()
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9a-f]{32}$`, first.ID)
	assert.NotEqual(t, first.ID, second.ID)
	assert.Equal(t, 300, first.ExpiresIn)
	assert.Equal(t, first.Image, second.Image, "the same random source draws the same image")

	encoded, ok := strings.CutPrefix(first.Image, "data:image/png;base64,")
	require.True(t, ok)
	data, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	picture, err := png.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, image.Rect(0, 0, 320, 112), picture.Bounds())

	answer := newCaptchaCode(rand.New(rand.NewPCG(11, 13)))
	assert.True(t, VerifyCaptcha(first.ID, answer))
	assert.False(t, VerifyCaptcha(first.ID, answer), "an answered captcha is used up")
	assert.True(t, VerifyCaptcha(second.ID, strings.ToLower(answer)))
}

func TestVerifyCaptchaAllowsOneGuess(t *testing.T) {
	for _, store := range captchaStoreFixtures {
		t.Run(store.name, func(t *testing.T) {
			expire := store.use(t)

			id := IssueCaptchaForTest("AC38X9")
			assert.True(t, VerifyCaptcha(id, "AC38X9"))
			assert.False(t, VerifyCaptcha(id, "AC38X9"), "a solved captcha cannot be replayed")

			id = IssueCaptchaForTest("AC38X9")
			assert.False(t, VerifyCaptcha(id, "AC38X8"))
			assert.False(t, VerifyCaptcha(id, "AC38X9"), "a wrong guess uses the captcha up")

			for _, tc := range []struct{ code, answer string }{
				{"AC38X9", "ac38x9"}, {"AC38X9", " AC3 8X9　"}, {"AC38X9", "ＡＣ３８ｘ９"},
				{"H2568W", "hzsgbw"}, // characters that no code has, read as those they look like
				{"ATX9TA", "47k974"},
				{"16", "16"}, // issued by the version before, whose answers were numbers
				{"47", "47"},
			} {
				assert.True(t, VerifyCaptcha(IssueCaptchaForTest(tc.code), tc.answer), "%q", tc.answer)
			}
			for _, answer := range []string{"", " ", "AC38X", "AC38X99", "AC-38X9", "9X83CA", "АC38X9"} {
				id := IssueCaptchaForTest("AC38X9")
				assert.False(t, VerifyCaptcha(id, answer), "%q", answer)
				assert.False(t, VerifyCaptcha(id, "AC38X9"), "the wrong answer %q uses the captcha up", answer)
			}

			assert.False(t, VerifyCaptcha(common.GetUUID(), "AC38X9"), "unknown id")
			assert.False(t, VerifyCaptcha("", "AC38X9"))
			assert.False(t, VerifyCaptcha("../"+id, "AC38X9"))

			id = IssueCaptchaForTest("AC38X9")
			expire()
			assert.False(t, VerifyCaptcha(id, "AC38X9"), "an expired captcha is refused")
		})
	}
}

func TestVerifyCaptchaHasOneWinnerUnderConcurrency(t *testing.T) {
	for _, store := range captchaStoreFixtures {
		t.Run(store.name, func(t *testing.T) {
			store.use(t)
			id := IssueCaptchaForTest("AC38X9")
			var winners atomic.Int32
			var group sync.WaitGroup
			for range 32 {
				group.Go(func() {
					if VerifyCaptcha(id, "AC38X9") {
						winners.Add(1)
					}
				})
			}
			group.Wait()
			assert.EqualValues(t, 1, winners.Load())
		})
	}
}

func TestMemoryCaptchaStoreDropsExpiredAndOldestEntries(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	store := newMemoryCaptchaStore(3, func() time.Time { return now })
	take := func(id string) bool {
		_, found, err := store.take(id)
		require.NoError(t, err)
		return found
	}

	require.NoError(t, store.put("first", "1"))
	now = now.Add(CaptchaTTL / 2)
	require.NoError(t, store.put("second", "2"))
	now = now.Add(CaptchaTTL / 2)
	require.NoError(t, store.put("third", "3"))
	assert.Len(t, store.entries, 2, "the expired entry is swept, the live one stays")

	require.NoError(t, store.put("fourth", "4"))
	require.NoError(t, store.put("fifth", "5"))
	assert.Len(t, store.entries, 3, "the store never holds more than its cap")
	assert.False(t, take("second"), "the oldest entry makes room")
	assert.True(t, take("third"))
	assert.True(t, take("fourth"))
	assert.True(t, take("fifth"))
	assert.Empty(t, store.entries)
}

func TestRedisCaptchaStoreSharesAnswersAndFailsClosed(t *testing.T) {
	server := useRedisCaptchaStore(t)

	captcha, err := NewCaptcha()
	require.NoError(t, err)
	key := "new-api:captcha:v1:" + captcha.ID
	assert.True(t, server.Exists(key))
	assert.Equal(t, CaptchaTTL, server.TTL(key))
	assert.False(t, VerifyCaptcha(captcha.ID, "999"))
	assert.False(t, server.Exists(key), "a checked captcha is deleted")

	id := IssueCaptchaForTest("AC38X9")
	server.Close()
	assert.False(t, VerifyCaptcha(id, "AC38X9"), "a Redis failure refuses the captcha")
	_, err = NewCaptcha()
	assert.Error(t, err)
}
