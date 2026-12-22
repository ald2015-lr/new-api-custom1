package i18n

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The web console saves its own language codes (zhCN, zhTW, fr, ...) in the
// user setting; backend messages must follow them, and languages without a
// backend locale fall back to English.
func TestLanguageFromUserSetting(t *testing.T) {
	require.NoError(t, Init())
	for _, tc := range []struct {
		saved string
		want  string
	}{
		{"zhCN", LangZhCN},
		{"zhTW", LangZhTW},
		{"zh-HK", LangZhTW},
		{"zh_TW", LangZhTW},
		{"zh_HK", LangZhTW},
		{"zh-Hant-TW", LangZhTW},
		{"zh", LangZhCN},
		{"en", LangEn},
		{"fr", LangEn},
		{"ja", LangEn},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/v1/chat/completions", nil)
		c.Set(string(constant.ContextKeyUserSetting), dto.UserSetting{Language: tc.saved})
		assert.Equal(t, tc.want, StatedLang(c), tc.saved)
	}
}

// TokenAuth puts the user's settings into the request. A user who saved no
// language must not be loaded again, which would cost a cache or database read
// on every relay request; a request without loaded settings still loads them.
func TestStatedLangLoadsTheUserOnlyWithoutLoadedSettings(t *testing.T) {
	previous := userLangLoaderFunc
	t.Cleanup(func() { userLangLoaderFunc = previous })
	loads := 0
	SetUserLangLoader(func(int) string {
		loads++
		return "zhTW"
	})

	relay, _ := gin.CreateTestContext(httptest.NewRecorder())
	relay.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	relay.Set("id", 7)
	relay.Set(string(constant.ContextKeyUserSetting), dto.UserSetting{})
	assert.Equal(t, "", StatedLang(relay))
	assert.Zero(t, loads)

	dashboard, _ := gin.CreateTestContext(httptest.NewRecorder())
	dashboard.Request = httptest.NewRequest("GET", "/api/user/self", nil)
	dashboard.Set("id", 7)
	assert.Equal(t, LangZhTW, StatedLang(dashboard))
	assert.Equal(t, 1, loads)
}

// A saved language or an Accept-Language header selects the language of a
// backend message. A reader who states neither gets DEFAULT_LANGUAGE, which is
// English when unset.
func TestBackendMessageLanguage(t *testing.T) {
	require.NoError(t, Init())
	t.Cleanup(func() { common.DefaultLanguage = "" })
	quota := map[string]any{"Remaining": "$0.10"}
	const english = "Insufficient user quota, remaining quota: $0.10"
	const chinese = "用户额度不足, 剩余额度: $0.10"
	for _, tc := range []struct {
		name            string
		defaultLanguage string
		saved           string
		acceptLanguage  string
		want            string
	}{
		{"nothing stated", "", "", "", english},
		{"no preference header", "", "", "*", english},
		{"nothing stated with a Chinese default", "zh-CN", "", "", chinese},
		{"nothing stated with an English default", "en", "", "", english},
		{"header wins over the default", "zh-CN", "", "en-US,en;q=0.9", english},
		{"header in a language without a locale", "zh-CN", "", "fr-FR", english},
		{"saved language wins over the header", "", "zhTW", "en-US", "使用者額度不足，剩餘額度：$0.10"},
		{"saved language", "zh-CN", "en", "", english},
	} {
		t.Run(tc.name, func(t *testing.T) {
			common.DefaultLanguage = tc.defaultLanguage
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			if tc.acceptLanguage != "" {
				c.Request.Header.Set("Accept-Language", tc.acceptLanguage)
			}
			if tc.saved != "" {
				c.Set(string(constant.ContextKeyUserSetting), dto.UserSetting{Language: tc.saved})
			}
			assert.Equal(t, tc.want, T(c, MsgQuotaUserInsufficient, quota))
		})
	}
}

// The built-in messages of a NovelAI account out of Anlas name no NovelAI
// English text and tell the user what to do, in the client's language.
func TestNovelAINoAnlasMessages(t *testing.T) {
	require.NoError(t, Init())
	for _, tc := range []struct {
		language string
		key      string
		want     string
		wait     string // the wait key of MsgNovelAIFreeOnlyV5Wait, at 3
	}{
		{"zh-CN", MsgNovelAINoAnlasV5, "NovelAI 账号的 Anlas 已用完，V5 非 Anlas 额度也已用完，暂时无法生成，请改用 V4.5 或更早的模型，或稍后再试。", ""},
		{"zh-CN", MsgNovelAINoAnlas, "NovelAI 账号的 Anlas 已用完，这次请求需要 Anlas（例如精准参考、多张参考图、超大尺寸），暂时无法生成。", ""},
		{"zh-TW", MsgNovelAINoAnlasV5, "NovelAI 帳號的 Anlas 已用完，V5 非 Anlas 額度也已用完，暫時無法生成，請改用 V4.5 或更早的模型，或稍後再試。", ""},
		{"en", MsgNovelAINoAnlas, "The NovelAI account is out of Anlas, and this request needs Anlas (for example Precise Reference, many reference images or a very large size), so it cannot be generated for now.", ""},
		// The free allowance only: the V5 allowance back in about a wait.
		{"zh-CN", MsgNovelAIFreeOnlyV5Wait, "V5 非 Anlas 额度已用完，约 3 小时后恢复；可以改用 V4.5，或在令牌设置里允许使用 Anlas。", MsgNovelAIWaitHours},
		{"zh-TW", MsgNovelAIFreeOnlyV5Wait, "V5 非 Anlas 額度已用完，約 3 小時後恢復；可以改用 V4.5，或在令牌設定裡允許使用 Anlas。", MsgNovelAIWaitHours},
		{"en", MsgNovelAIFreeOnlyV5Wait, "The V5 free allowance is used up and should be back in about 3 min. You can use V4.5, or allow Anlas in the token settings.", MsgNovelAIWaitMinutes},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/images/generations", nil)
		c.Request.Header.Set("Accept-Language", tc.language)
		if tc.wait != "" {
			wait := T(c, tc.wait, map[string]any{"Count": 3})
			assert.Equal(t, tc.want, T(c, tc.key, map[string]any{"Wait": wait}), tc.language+" "+tc.key)
			continue
		}
		assert.Equal(t, tc.want, T(c, tc.key), tc.language+" "+tc.key)
	}
}

// A key missing from a locale, or a template that does not parse, reaches
// clients as the raw key.
func TestLocalesRenderEveryKey(t *testing.T) {
	require.NoError(t, Init())
	keysFile, err := parser.ParseFile(token.NewFileSet(), "keys.go", nil, parser.SkipObjectResolution)
	require.NoError(t, err)
	var declared []string
	ast.Inspect(keysFile, func(node ast.Node) bool {
		if spec, ok := node.(*ast.ValueSpec); ok {
			for _, value := range spec.Values {
				if literal, ok := value.(*ast.BasicLit); ok {
					key, err := strconv.Unquote(literal.Value)
					require.NoError(t, err)
					declared = append(declared, key)
				}
			}
		}
		return true
	})
	slices.Sort(declared)

	keysByLang := make(map[string][]string)
	for _, lang := range SupportedLanguages() {
		data, err := localeFS.ReadFile("locales/" + lang + ".yaml")
		require.NoError(t, err)
		var messages map[string]string
		require.NoError(t, yaml.Unmarshal(data, &messages))
		for key := range messages {
			keysByLang[lang] = append(keysByLang[lang], key)
		}
		slices.Sort(keysByLang[lang])
	}
	for _, lang := range SupportedLanguages() {
		assert.Equal(t, declared, keysByLang[lang], lang)
		for _, key := range keysByLang[lang] {
			text := Translate(lang, key, map[string]any{})
			assert.NotEqual(t, key, text, "%s %s", lang, key)
			assert.False(t, strings.Contains(text, "{{"), "%s %s: %s", lang, key, text)
		}
	}
}

// Web console responses carry the English source text as message_key plus its
// params, and the web console translates them. The backend sends the same body
// whatever language the request asks for.
func TestWebConsoleMessageResponse(t *testing.T) {
	require.NoError(t, Init())
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{
			name: "params",
			err:  common.NewMessage("Channel {{name}} (#{{id}}) does not exist", map[string]any{"name": "{{id}}", "id": 7}),
			want: `{"success":false,"message":"Channel {{id}} (#7) does not exist","message_key":"Channel {{name}} (#{{id}}) does not exist","message_params":{"id":7,"name":"{{id}}"}}`,
		},
		{
			name: "no params",
			err:  common.NewMessage("Invalid parameters"),
			want: `{"success":false,"message":"Invalid parameters","message_key":"Invalid parameters"}`,
		},
		{
			name: "plain error",
			err:  errors.New("record not found"),
			want: `{"success":false,"message":"record not found"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest("GET", "/api/channel/7", nil)
			c.Request.Header.Set("Accept-Language", "zh-CN")
			common.ApiError(c, tc.err)
			assert.JSONEq(t, tc.want, recorder.Body.String())
		})
	}
}

// Server log lines are English. DEFAULT_LANGUAGE=zh-CN prints the Chinese text of
// the lines that have one in common/log_text.zh-CN.json.
func TestServerLogLanguage(t *testing.T) {
	t.Cleanup(func() { common.SetLogLanguage("") })
	const line = "channel #%d has %d unfinished tasks"
	assert.Equal(t, "channel #7 has 2 unfinished tasks", common.LogText(line, 7, 2))
	common.SetLogLanguage("zh-CN")
	assert.Equal(t, "渠道 #7 未完成的任务有: 2", common.LogText(line, 7, 2))
	assert.Equal(t, "a line without a Chinese text: x", common.LogText("a line without a Chinese text: %s", "x"))
	assert.Equal(t, "任务进度轮询开始", common.LogText("task progress polling started"))
	assert.Equal(t, "渠道 #3 的内容审查拒绝了请求：来源=rule，详情=preset:en-reveal-cot", common.LogText("content moderation rejected a request on channel #%d: source=%s, detail=%s", 3, "rule", "preset:en-reveal-cot"))
	assert.Equal(t, "渠道 #3 的内容审查失败（timeout），该渠道设置了审查失败时放行，请求已发送", common.LogText("content moderation failed on channel #%d (%s); the request was sent because the channel lets requests through on failure", 3, "timeout"))
	assert.Equal(t, "渠道 #3 的一条内容审查规则不是有效的正则表达式，已跳过", common.LogText("content moderation rule of channel #%d is not a valid regular expression and is skipped", 3))
	assert.Equal(t, "渠道 #3 的审查接口测试：ok（状态 200，12 毫秒）", common.LogText("content moderation probe of channel #%d: %s (status %d, %d ms)", 3, "ok", 200, 12))
	assert.Equal(t, "渠道 #3 开启了向 OpenAI 发送用户安全标识，但本次启动的加密密钥是随机的（没有设置 CRYPTO_SECRET 或 SESSION_SECRET，也没有使用数据库里保存的登录签名密钥），发送给 OpenAI 的标识重启后会改变", common.LogText("send_safety_identifier is on for channel #%d but the crypto secret is random for this start (no CRYPTO_SECRET or SESSION_SECRET, and no login signing key kept in the database is in use); the identifier sent to OpenAI changes after a restart", 3))
	assert.Equal(t, "已设置 SESSION_SECRET：用它签名登录，「重启或更新后保持用户登录」开关不起作用", common.LogText("SESSION_SECRET is set: it signs logins, and the keep users signed in after restarts setting has no effect"))
	assert.Equal(t, "重启或更新后保持用户登录：无法读取或保存登录签名密钥（sqlite error 1），本次启动使用随机密钥，所有用户现在要重新登录，下次重启后也要再登录一次", common.LogText("keep users signed in after restarts: could not load the login signing key (%s); this start uses a random key, so every user must sign in again now and after the next restart", "sqlite error 1"))
	assert.Equal(t, "NovelAI 渠道 #3 的 KEY #1 返回 402（Not enough Anlas），该请求约需 62 Anlas；改按 Opus 基础规格重发：1536x1536 → 1024x1024, steps 40 → 28",
		common.LogText("NovelAI channel #%d key #%d answered 402 (%s) to a request of about %d Anlas; sending it again within Opus's free limits: %s", 3, 1, "Not enough Anlas", 62, "1536x1536 → 1024x1024, steps 40 → 28"))
	assert.Equal(t, "NovelAI 响应在发送 9459 字节后中断，按 1 张图片计费: context canceled",
		common.LogText("NovelAI response stopped after %d bytes, billing %d images: %s", 9459, 1, "context canceled"))
	assert.Equal(t, "指纹基准登记运行 7：发往参考源 3 的请求发生 panic：string\n(stack)",
		common.LogText("fingerprint registration run %d: a request to reference %d panicked: %T\n%s", 7, 3, "a panic value", "(stack)"))
	assert.Equal(t, "渠道账单超出了预扣金额，按实际金额全额扣费：provider=novelai 实际=0.102 美元 预扣=0.05 美元 用户=7 模型=nai-diffusion-5-full",
		common.LogText("provider bill exceeds its reservation and is charged in full: provider=%s actual_usd=%s reserved_usd=%s user=%d model=%s", "novelai", "0.102", "0.05", 7, "nai-diffusion-5-full"))
	assert.Equal(t, "NovelAI 渠道 #3 的 KEY #1 Anlas 不足，这次请求不花 Anlas 无法生成：NovelAI answered 402 (Not enough Anlas. Required: 30, Available: 1)",
		common.LogText("NovelAI channel #%d key #%d is out of Anlas and the request cannot be generated without them: %s", 3, 1, "NovelAI answered 402 (Not enough Anlas. Required: 30, Available: 1)"))
	assert.Equal(t, "NovelAI 渠道 #3 没有付得起这次请求的 KEY，这次请求不花 Anlas 无法生成：the account has 0 Anlas, the request costs about 30; another channel may serve it",
		common.LogText("NovelAI channel #%d has no key that can pay the request, which cannot be generated without Anlas: %s", 3, "the account has 0 Anlas, the request costs about 30; another channel may serve it"))
	assert.Equal(t, "NovelAI 渠道 #3 的 KEY #1 Anlas 不足（the account has 1 Anlas, the request costs about 62），约需 62 Anlas 的请求直接按 Opus 基础规格发送：steps 40 → 28",
		common.LogText("NovelAI channel #%d key #%d is out of Anlas (%s), sending a request of about %d Anlas within Opus's free limits directly: %s", 3, 1, "the account has 1 Anlas, the request costs about 62", 62, "steps 40 → 28"))
	assert.Equal(t, "NovelAI 渠道 #3 的 KEY #1 付不起这次请求（NovelAI answered 402 (Not enough Anlas. Required: 30, Available: 0)），改用渠道的其他 KEY",
		common.LogText("NovelAI channel #%d key #%d cannot pay the request (%s), trying another key of the channel", 3, 1, "NovelAI answered 402 (Not enough Anlas. Required: 30, Available: 0)"))
	assert.Equal(t, "NovelAI 渠道 #3 的 KEY #0 已跳过：the account has 5 Anlas, the request costs about 62",
		common.LogText("NovelAI channel #%d key #%d skipped: %s", 3, 0, "the account has 5 Anlas, the request costs about 62"))
	assert.Equal(t, "NovelAI 渠道 #3 的 KEY #0 上这次请求要花 Anlas，先试渠道里可能不花 Anlas 出图的其他 KEY",
		common.LogText("NovelAI channel #%d key #%d: the request costs Anlas there, so the channel's keys that may generate it free are tried first", 3, 0))
	assert.Equal(t, "读取 NovelAI 渠道 #3 的 KEY #1 的账户信息失败，图片按 Anlas 计价：HTTP 401",
		common.LogText("NovelAI account read of channel #%d key #%d failed, its images are priced by their Anlas: %s", 3, 1, "HTTP 401"))
	assert.Equal(t, "保存 NovelAI 渠道 #3 的账号读取结果失败：database is locked",
		common.LogText("failed to store the NovelAI account reading of channel #%d: %v", 3, "database is locked"))
	assert.Equal(t, "NovelAI 渠道 #3：通知 novelai_v5_used_up_3 没有发给任何 root 用户",
		common.LogText("NovelAI channel #%d: no root user accepted the notice %s", 3, "novelai_v5_used_up_3"))
	assert.Equal(t, "登录会话 750adb1c（用户 7）：来自 192.0.2.7 的客户端没有存下 3600 秒前发出的刷新令牌，已再发一次",
		common.LogText("login session %s of user %d: the client at %s did not keep the refresh token issued %d s ago and got it again", "750adb1c", 7, "192.0.2.7", 3600))
	assert.Equal(t, "登录会话 750adb1c（用户 7）已吊销（refresh_reuse）：收到 2 次轮换之前的旧刷新令牌，来源 192.0.2.7，当前令牌已发出 90 秒",
		common.LogText("login session %s of user %d revoked (refresh_reuse): a refresh token from %d rotations ago was presented from %s, %d s after the current one was issued", "750adb1c", 7, 2, "192.0.2.7", 90))
	common.SetLogLanguage("en")
	assert.Equal(t, "channel #7 has 2 unfinished tasks", common.LogText(line, 7, 2))
}
