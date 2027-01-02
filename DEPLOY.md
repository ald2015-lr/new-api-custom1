# 部署说明（定制版）

本仓库是 [new-api](https://github.com/QuantumNous/new-api) 的定制分支，改动集中在 Waffo Pancake 支付网关：结算币种改为 CNY、最低充值数量默认 50、手续费转嫁给用户。

镜像由 `.github/workflows/docker-ghcr.yml` 自动构建并发布到 GitHub Container Registry：

```
ghcr.io/ald2015-lr/new-api-custom1:latest      # 跟随最新一次成功构建
ghcr.io/ald2015-lr/new-api-custom1:<短 SHA>     # 锁定某次构建，例如 82a7684
```

仓库 2026-09-27 从 `henfailsf2/new-api-custom` 迁到 `ald2015-lr/new-api-custom1`，镜像地址随之改变，旧地址不再更新。

多架构 `linux/amd64` + `linux/arm64`。包是公开的，拉取不需要登录。若日后把包改成私有，服务器上需要先登录（PAT 权限 `read:packages`）：

```bash
echo "<你的 PAT>" | docker login ghcr.io -u ald2015-lr --password-stdin
```

---

## 一、首次部署

数据库用的是外部 MySQL，容器里只跑应用和 Redis。

```bash
# 1. 拉代码（只需要 deploy 目录里的两个文件，也可以手动 scp 过去）
git clone https://github.com/ald2015-lr/new-api-custom1.git
cd new-api-custom1/deploy

# 2. 配置数据库连接
cp .env.example .env
vi .env          # 填 SQL_DSN，格式 user:password@tcp(host:port)/dbname

# 3. 启动
docker compose pull
docker compose up -d
docker compose logs -f new-api
```

服务监听 `3009`（容器内 `3000`）。日志出现 `server started` 且 `curl -s localhost:3009/api/status` 返回 `"success":true` 即为正常。

`.env` 已被 `.gitignore` 忽略，不会进 Git。仓库里任何文件都不要写真实密码。

---

## 二、从官方镜像平滑切换

现状：跑的是 `calciumion/new-api:latest`，数据在外部 MySQL。切换只是换二进制，数据库不动，所以**不会丢数据**。但顺序不能错——新容器启动时会跑 `AutoMigrate`，那是唯一有风险的动作。

### 1. 先备份数据库（不可跳过）

```bash
mysqldump -h <db-host> -u <user> -p --single-transaction --routines \
  <dbname> > newapi-$(date +%F-%H%M).sql
```

`--single-transaction` 保证 InnoDB 下不锁表。备份文件大小确认一下不是 0 再往下走。

### 2. 记下旧容器的配置

```bash
docker inspect new-api-alpha-us --format '{{json .Config.Env}}' | tr ',' '\n'
docker inspect new-api-alpha-us --format '{{json .Mounts}}' | tr ',' '\n'
```

对照 `deploy/docker-compose.yml`，确认环境变量和你现在跑的一致（尤其是 `SQL_DSN`；旧容器设置了 `SESSION_SECRET` 的，把同一个值写进 `deploy/.env`，否则切换后所有用户要重新登录一次，见第二十二节）。**旧容器的 `./data` 目录要一起带过来**——里面有上传的文件和本地缓存，虽然主数据在 MySQL，但丢了会导致图片/附件 404：

```bash
cp -a /旧目录/data  /新目录/deploy/data
cp -a /旧目录/logs  /新目录/deploy/logs   # 可选
```

### 3. 停旧容器，起新容器

两个容器都占 3009，必须先停后起：

```bash
docker stop new-api-alpha-us            # 只 stop，不要 rm，留着回滚
cd /新目录/deploy
docker compose up -d
docker compose logs -f new-api
```

日志里会有 `AutoMigrate` 相关输出。看到服务正常监听后，立即验证：

- 后台能登录，用户/渠道/日志数据都在
- 发一次 API 请求，确认计费正常扣费
- 支付页面显示的最低充值数量是 **50**
- 用 50 元档试算，用户实付应该显示 **55.78**

确认无误后再清理旧容器：

```bash
docker rm new-api-alpha-us              # 确认新版跑稳了再执行
```

### 4. 切换后要做的配置检查

`WaffoPancakeMinTopUp`、三个手续费配置项都是数据库 `options` 表里的持久化配置。你的库里原本没有这几行，所以第一次启动会用代码默认值（50 / 转嫁开启 / 0.039 / 3.6）。想改的话去**后台 → 系统设置 → 支付网关 → Waffo Pancake → 计价与手续费**，改完立即生效，不用重启。

注意：**一旦在后台点过保存，这些值就写进数据库了，此后数据库优先于代码默认值**。以后再调只能走后台，改代码重新构建不会生效。查当前实际值：

```sql
SELECT `key`, `value` FROM options WHERE `key` LIKE 'WaffoPancake%';
```

（`key` 是 MySQL 保留字，反引号不能省。）

---

## 三、合并上游更新并重新构建

当前基线：`v1.0.0` 正式版（2027-01-01 合并，更新前后要做的事见第五十二节）。历次同步：rc.30 → rc.40（2026-09-27）→ rc.41（2026-10-01）→ rc.42 + 上游 `main` 到 `7aa3531ef` 的 1 个修复提交（2026-10-08）→ rc.46（2026-10-22）→ rc.49（2026-11-11）→ rc.51（2026-11-25）→ rc.52（2026-11-28）→ v1.0.0（2027-01-01），每次都以合并提交进入 `main`，保留上游的提交历史。上游发新版时：

```bash
git remote add upstream https://github.com/QuantumNous/new-api.git   # 只需一次
git fetch upstream --tags

git checkout main
git merge <新的 release tag>   # 上游最新的那个，例如 v1.0.1；不要用 upstream/main
```

冲突大概率出现在这几个文件（就是定制改动所在的位置）：

| 文件 | 定制内容 |
|---|---|
| `service/waffo_pancake.go` | 三处 `USD` → `CNY` |
| `setting/payment_waffo_pancake.go` | `MinTopUp = 50`，三个手续费变量 |
| `controller/topup_waffo_pancake.go` | `getWaffoPancakePayMoney` 里的反推逻辑（1.0 起参数是 `topUpQuantity`，同时返回优惠前的价格；上游直接用 `payMoney` 算价，报价和下单两处都要改回它） |
| `model/option.go` | 三个手续费键、`LogResponseModelEnabled` 的注册与解析 |
| `web/src/features/system-settings/integrations/*` | 「计价与手续费」UI |
| `web/src/i18n/locales/*.json` | 46 条新文案（注意保持 `footer.new\u0061pi…` 那个键的转义形式不变，别用 JSON 库整体重写这些文件） |
| `router/web-router.go`、`middleware/cache.go`、`middleware/rate-limit.go`、`middleware/frontend_static.go` | 静态资源不计入页面限流、缺失 chunk 返回 404、immutable 缓存与 304、页面/静态限流在 Redis 故障时放行（见第六节）；页面请求被限流时返回自动重试的提示页（`writeWebRateLimited`）；静态文件优先返回构建时生成的 `.br`，每种编码各有 ETag、可压缩文件的响应都带 `Vary`（见第二十节） |
| `service/relay_error.go`（rc.40 前在 `controller/relay.go`） | `DecideRelayRetry` 开头的"已向客户端输出就不再重试"守卫 |
| `controller/relay.go` | defer 里流已开始时改走 `helper.StreamErrorData`（名字是上游的，内容是定制的：记下失败，再用 `WriteStreamError` 按客户端协议写）；先屏蔽上游余额错误，再取 `ForClient()` |
| `relay/helper/stream_scanner.go`、`stream_error.go`、`common.go` | 裸 `[DONE]`、流内错误事件、写超时续期。`WriteStreamError` 一个请求只写一次；处理函数自己把错误写给客户端、再按已输出的部分扣费的地方（1.0 起有 Claude、Chat 经 Responses、OpenAI 三处）用 `ReportStreamFailure`，它会屏蔽上游余额错误并加请求 ID；`EmptyStreamWaived` 和 `relay/request_billing.go` 的 `WaiveEmptyStreamFailure` 是一对，新增文字流的入口时两处都要走到，否则打开「无输出失败不扣费」的渠道会给客户端一个空的 200 |
| `relay/channel/openai/relay-openai.go` | `thinking_to_content` 交错思考 |
| `relay/channel/openai/helper.go`（`handleClaudeFormat`、`finishClaudeStream` 给 Claude 客户端的收尾、`handleLastResponse`、`processTokenData`）、`relay/channel/openai/relay-openai.go`（`OaiStreamHandler` 的事件循环和收尾、`OpenaiHandler` 的 usage 回退）、`relay/channel/gemini/relay-gemini.go`（`GeminiChatStreamHandler` 给 Claude 客户端收尾时沿用帧里已给的结束原因），测试 `relay/channel/openai/stream_interruption_test.go`、`relay/channel/gemini/relay_gemini_usage_test.go` | OpenAI 类型渠道的流式输出（见第七节）：OpenAI 格式的事件收到就转发，只有仅含 usage 的事件留到下一个事件或结束时按 include_usage 决定（不再晚一个事件，关掉保活时响应头也不再等第二个事件）；客户端不要 usage 时只丢仅含 usage 的块，带 choices 的块去掉 `usage` 字段照发；转成 Claude 格式时中途不带 choices 的块（心跳、只有 usage 或 usageMetadata 的块，Gemini 渠道同样）不再结束消息，Gemini 帧给的 MAX_TOKENS、SAFETY 等结束原因在收尾时保留，最后一块没能结束消息（带 choices、没有 finish_reason）时收尾补发 `message_delta` 和 `message_stop`；Claude、Gemini 客户端在上游不给 usage 时按回答文本估算输出，解码失败的块在收集文本时记一次软错误，不再交给格式转换（否则同一块会记两次错误）；非流式回答的输出 token 由本地计数时日志记为本地计费，上游给了输出 token、只用估算补提示词时仍记为上游（和流式一样）。1.0 起转成 Claude 格式用上游的有状态转换器，用量、工具和结束原因由上游的 `scanChatStream` 采集，「收到就转发」和收尾是定制的：Claude 客户端总有且只有一个结束，上游第一个事件就是错误时返回错误去退款、重试。上游改这几个函数时保留这些行为，两个测试文件里的用例会检查 |
| `relaykit/.../gemini_chat/to_oai_chat_resp.go` | thought 与正文分字段；`GeminiPartialFunctionCalls`（复用有状态转换里的分段参数拼接，给 `GeminiChatStreamHandler` 的逐帧转换用）；`preparePartialFunctionCalls` 对没有待拼接分段、标了 `willContinue: false` 的整段调用原样放行，保留 `args` |
| `relaykit/.../oai_chat/to_gemini_chat_resp.go`（`ChatToGeminiStreamState` 的 `ConvertChunk`、`Finalize`）、`relaykit/dto/gemini.go`（`GeminiChatResponse.UnmarshalJSON`）和新文件 `relaykit/dto/whole_counts.go`（`ChatCompletionsStreamResponse`、`OpenAITextResponse`、`OpenAIResponsesResponse`、`ClaudeUsage` 的 `UnmarshalJSON`）、`relaykit/relayconvert/response_compat.go`（`GeminiPartialFunctionCalls` 别名）、`relay/channel/gemini/relay-gemini.go`（`GeminiChatHandler` 没有 candidates 时返回错误、`GeminiChatStreamHandler` 先拼接分段的函数调用参数），测试 `relaykit/.../oai_chat/to_gemini_chat_resp_test.go`、`relaykit/dto/gemini_response_test.go`、`relaykit/dto/usage_merge_test.go`、`relay/channel/gemini/relay_gemini_usage_test.go` | 上游不规范输出的兼容和 Gemini 渠道的错误计费（见第七节）：转成 Gemini 格式时，finish_reason 之后又来的正文照常转发，流结束时用最后一个结束原因；token 数写成 8.0、1e3、"8" 或 Gemini finishReason 写成数字时仍能解码（先严格解码，失败才改写后再解一次，带小数的 token 数仍然报错）；Gemini 渠道非流式回答没有 candidates（含提示词被拦截）时走错误流程，不记消费、不扣费；Gemini 分段流式输出的函数调用参数拼成一个完整调用再发给 OpenAI、Claude 客户端。上游改这些函数时保留这些行为，测试文件里的用例会检查；`dto.Usage` 被 8 个结构体内嵌，不能直接给它加 `UnmarshalJSON`（会被提升到外层结构体） |
| `service/http.go`（新函数 `IOCopyJSONBytesGracefully`），以及在 new-api 自己生成的非流式正文上改用它的 `relay/channel/openai/relay-openai.go`（`OpenaiHandler`）、`relay/channel/openai/chat_via_responses.go`（`OaiResponsesToChatHandler`、`OaiResponsesToChatBufferedStreamHandler`）、`relay/channel/openai/responses_via_chat.go`（`OaiChatToResponsesHandler`）、`relay/channel/gemini/relay-gemini.go`（`GeminiChatHandler`）、`relay/channel/gemini/relay_responses.go`（`GeminiResponsesHandler`）、`relay/channel/claude/relay-claude.go`（`HandleClaudeResponseData`）；`relay/channel/openai/responses_via_chat.go` 的 `OaiChatToResponsesStreamHandler`（要求结束事件、中途断开时发流内错误）；测试 `relay/channel/openai/stream_interruption_test.go`、`relay/channel/gemini/relay_gemini_usage_test.go`、`relay/channel/claude/relay_claude_test.go` | 格式转换后的非流式回答（OpenAI 类型渠道的 Claude、Gemini 客户端，强制格式化，Gemini、Claude 渠道的转换，Chat 与 Responses 互转）按 `application/json` 返回，不再带上游的 Content-Type（`text/html` 之类，或 Chat 经 Responses 转发、上游回 SSE 时的 `text/event-stream`），其他上游响应头照旧；原样透传的回答仍沿用上游的 Content-Type。高级自定义渠道（类型 58）用 Chat 上游回答 Responses 流时，上游在 finish_reason 和 `[DONE]` 之前断开，客户端收到流内 `error` 事件，不再收到 `response.completed`（见第七节）。上游改这些处理函数、或新增把上游回答转换后再写出的地方时，照样用 `IOCopyJSONBytesGracefully` 写出；三个测试文件里的用例会检查 |
| `setting/operation_setting/general_setting.go`（`PingIntervalSeconds` 的默认值）、前端 `web/src/features/system-settings/models/index.tsx`（`general_setting.ping_interval_seconds` 的默认值），测试 `relay/helper/keepalive_writer_test.go`；`.env.example`（`RELAY_TIMEOUT` 的说明） | 保活心跳的默认间隔是 10 秒，上游是 60 秒（见第十三节），开关仍默认关闭；`.env.example` 写明 `RELAY_TIMEOUT` 是包含读完回答的总时限、建议保持 0。上游改这几处默认值或说明时保留这两点 |
| `controller/relay.go`（`Relay` 的重试循环每次尝试开始时清空 `ContextKeyAdminRejectReason` 和 `ContextKeyLocalCountTokens`），测试 `router/relay_router_test.go`（`TestGeminiEmptyCandidatesRejectReasonStaysWithItsAttempt`） | 管理员看到的拒绝原因（`admin_info.reject_reason`）只属于给出它的那次尝试：Gemini 渠道回答没有 candidates、换渠道重试成功时，成功那次的消费记录不再带上 `gemini_empty_candidates`（见第七节），也不会因为上一次的估算被记成本地计费。上游改重试循环、或新增在回答里记拒绝原因的地方时保留这一点 |
| `model/log_other.go`（`publicRejectCode`，`formatLogOtherJSON` 读日志时由 `admin_info.reject_reason` 推出公开的 `other.reject_code`，存的 `reject_code` 不采信）；记录原因的地方：`relay/channel/openai/relay-openai.go`（`noteRejectedFinish`、`NoteResponsesContentFilter`，`observeStreamChoices` 多一个 gin context 参数）、`relay/channel/openai/{relay_responses,chat_via_responses,responses_via_chat}.go`、`relay/responses_websocket.go`、`relay/channel/gemini/relay-gemini.go`（`noteGeminiFilteredAnswer`，1.0 起只在上游的 `observeGeminiResponse` 里调用一次，流式、非流式和各种格式都经过那里；共用 `geminiFilterFinishReasons`）；`service/relay_usage_observer.go`（`gemini_finish_reason=`、`openai_finish_reason=sensitive` 归入内容过滤，`openai_finish_reason=refusal` 归入拒绝）；前端 `web/src/features/usage-logs/lib/{format,export}.ts`（`getRejectReasonText`）、`components/columns/common-logs-columns.tsx`（原因排在「详情」第一项；各列收窄，1280 像素宽时不用左右滚动就能看到「详情」）、`components/dialogs/{details-dialog,log-detail-layout}.tsx`；测试 `model/log_format_test.go`、`relay/channel/openai/chat_via_responses_test.go`、`relay/channel/gemini/relay_gemini_usage_test.go`、`controller/responses_websocket_test.go` | 用户在使用日志里看到回答为什么没有输出（见第七节）。原始原因可能是任何文字，只有管理员能看到；用户只拿到 `reject_code`。新增一种原始原因时，要在 `publicRejectCode` 里加一项（需要新的 `reject_code` 时，`getRejectReasonText`、`REJECT_CODES`、`rejectTextsSchema` 和后端的 `logRejectCodes` 里也各加一项），否则用户看不到原因。上游改这些处理函数时保留记录原因的调用，它们不影响计费、重试和模型状态 |
| `setting/operation_setting/log_setting.go`（`LogSetting.RejectTexts`、`NormalizeLogRejectTexts`，按用户看到的字符计数用 `github.com/rivo/uniseg`）、`controller/option.go`、`model/option.go`（保存前整理和检查）、`controller/log.go`（`logPage` 和导出最后一行的 `reject_texts`）；前端 `web/src/features/system-settings/maintenance/{log-settings-section,reject-texts-fields}.tsx`、`reject-texts.ts`、`web/src/features/system-settings/operations/{index,section-registry}.tsx`（设置的默认值和传给表单的值）、`web/src/features/usage-logs/{api,constants,types}.ts`、`components/usage-logs-table.tsx` 和 `lib/columns.ts`（把列表接口给的提示交给各列，少了它列表会悄悄变回默认文字）、`components/columns/common-logs-columns.tsx`（鼠标停在「详情」上显示完整的短标题）、`components/dialogs/{details-dialog,export-logs-dialog}.tsx`；测试 `controller/option_access_test.go`、`controller/log_export_test.go`、`web/src/features/system-settings/maintenance/__tests__/log-settings.test.tsx`、`web/src/features/usage-logs/components/__tests__/{reject-reason,mobile-card,export-dialog}.test.tsx`、`web/src/features/usage-logs/__tests__/logs-error-state.test.tsx` | 管理员自己写的「没有输出」提示（见第七节）。只在显示时替换默认文字，不写进日志；没有设置时接口返回和以前逐字节相同 |
| 新文件 `relay/common/client_tools.go`（`ToolUse`：回答里要客户端执行的工具数、请求带回的工具结果数、是同一次提问的第几次请求）；计数的地方：`relay/common/tool_usage.go`（`CountBillableToolCall` 在保留名和价格判断之前加一次，计费计数不变；上游 1.0 的 `CountBillableToolCallOnce` 也经过它）、`relay/common/relay_info.go`（`InitChannelMeta` 每次尝试清零）、`relay/channel/openai/{relay-openai,relay_responses,chat_via_responses}.go`（`startedToolCalls` 从 `observeStreamChoices` 拆出，`CountClientTools`、`CountStreamClientTools`）、`relay/responses_websocket.go`、`relay/channel/{xai/text,cloudflare/relay_cloudflare,ollama/stream}.go`；写日志：`service/log_info_generate.go`（`GenerateTextOtherInfo` 写公开的 `other.tool_use`，客户端自己发的请求改写 `other.client_task`）；新文件 `relay/common/client_task.go`（`ClientTask`：从客户端原始请求认出起标题、打标签、推荐追问、压缩历史）和 `relay/common/client_task_rules.go`（规则表）；前端 `web/src/features/usage-logs/lib/{format,export}.ts`（`getToolUseText`、`getClientTaskText`）、新文件 `components/request-tag.tsx`（两种标记共用的彩色标签）、`components/columns/common-logs-columns.tsx`、`components/common-log-mobile-card.tsx`、`components/dialogs/details-dialog.tsx`（打开时焦点在内容顶部，不再跳到末尾的复制按钮）；测试 `relay/common/tool_usage_test.go`、`relay/common/client_task_test.go`、`relay/channel/openai/stream_tool_billing_test.go`、`router/relay_router_test.go`（`TestConsumeLogShowsToolUse`）、`controller/responses_websocket_test.go`、`model/log_format_test.go` | 使用日志标出「工具调用 · 第 N 次」和「生成标题」等客户端自己发的请求，让用户看出一次提问的多条扣费是多次请求（见第三十二节）。`tool_use` 只存数字，不存工具名、参数和结果；`client_task` 只存种类，不存提示词和客户端名称；都不参与计费。上游新增返回工具调用的处理函数时，走 `CountBillableToolCall` 的自动计入（1.0 起 Chat 转 Responses 也是，`responses_via_chat.go` 里定制的计数已去掉，不要再加一次），其他的要自己加计数（Responses 格式用 `ObserveResponsesClientTools`） |
| `common/constants.go`、`model/log_other.go`、`web/src/features/system-settings/maintenance/log-settings-section.tsx` | 「在使用日志中显示响应模型」开关（默认关；关闭时日志接口不返回 `response_model`，黄色「响应模型」标记对所有人隐藏） |
| `model/log.go`（`LogCountCap`、`countLogsUpToCap`、`boundLogPage`，`GetAllLogs` / `GetUserLogs` 多返回 `totalCapped`）、`controller/log.go`（`logPage`、`logPageQuery`）；前端 `web/src/components/data-table/hooks/use-data-table.ts`（`totalCountCapped`、`isPlaceholderData`，跳转完成前不重复调 `ensurePageInRange`）、`web/src/hooks/use-table-url-state.ts`（`ensurePageInRange` 用 `useCallback` 保持同一个函数，并返回是否跳转）、`core/pagination.tsx`、`web/src/tanstack-table.d.ts`（`TableMeta`，`ColumnMeta` 改用库自己的类型参数）、`features/usage-logs/components/usage-logs-table.tsx`（把 `total_capped` 和 `isPlaceholderData` 交给表格；同一文件还有第二十节第 9 条的加载失败重试和 `other` 只解析一次）、`web/src/routes/_authenticated/usage-logs/$section.tsx`（`pageSize` 最多 100） | 使用日志列表最多数 1 万条，超过时返回 `total_capped`、显示「10,000+」并可继续往后翻页（见第二十一节）；页码或每页条数小于 1 时按默认值，不会一次返回全部日志；上游改这两个列表函数时保留有上限的计数和每页条数；上游改这两个分页 hook 时保留「只跳一次」的写法，否则打开最后一页之后的页会卡住标签页 |
| `model/quota_settlement.go`（上游 1.0 的新文件：`quotaSettlement`、`SettleWalletQuota` 的 `chargedAt` 参数，定制的 `SubscriptionPayer.Settle`）、`model/subscription.go`、`service/{billing_session,funding_source,quota,task_billing}.go`、`relay/common/relay_info.go`、`service/log_info_generate.go` | 余额（或订阅）和令牌的结算在上游的同一个事务里；结算超出订阅剩余额度时，订阅扣满、超出部分按套餐设置转扣钱包（见第九节），请求、任务和 `PostConsumeQuota` 都走 `SubscriptionPayer.Settle`，不要换回上游只封顶、不转扣的写法；订阅优先回退钱包：`user_subscriptions` 只按列更新（不再整行 `Save`），「是否允许回退钱包」看套餐当前设置而不是购买时的快照（见第九节） |
| 新文件 `model/batch_flush.go`（`FlushBatchUpdates`、`flushUserBatchedDeltas`；1.0 起队列用上游的结构 `batchRow`、`batchDelta`、`writingBatch`、`batchGeneration`，怎么写库是定制的）、`model/postgres_conn.go`（`model/main.go` 用 `openPostgres` 连接 PostgreSQL，不让 pgx 把丢了回答的语句报成没发出去）、`model/shutdown_save.go`、`service/server_stop.go`（停机时等退款和结算；`middleware.TrackRequest` 在 `router/relay-router.go` 最前面和 `controller/responses_websocket.go`，`main.go` 的 `ConnContext`）、`model/subscription_active.go`（`HasActiveUserSubscription` 从 `model/subscription.go` 搬来加了缓存）、`common/redis_pause.go`；`model/user.go`（`updateUserQuotaUsedQuotaAndRequestCount`、`flushUserRefundsLocked` 返回错误）、`model/usedata.go`（`SaveQuotaDataCache`）、`model/subscription.go`（预扣、结算、重置套餐）、`model/channel_quota_limit.go`、`model/audit_log.go`（`RecordAuditLogForUsers`）、`main.go`（停机）、`common/redis.go`（`ParseRedisOption`）、`common/init.go`（`RELAY_HTTP2_PING_IDLE_TIMEOUT` 默认 30）、`relay/helper/stream_scanner.go`（`RenewStreamWriteDeadline`，由 `controller.Relay` 最后调用）、`pkg/cachex/hybrid_cache.go`、`middleware/rate-limit.go`（`common.RedisWithFallback`）；测试 `model/batch_update_flush_test.go`、`model/subscription_reset_test.go`、`model/channel_quota_limit_snapshot_test.go`、`common/redis_test.go`、`service/billing_session_test.go` | 用量不丢、不重复，请求不排队等数据库（见第四十四节）。写库只有 `FlushBatchUpdates` 一个入口：上游的 `flushBatch`、`drainBatch`、`InitBatchUpdater` 返回的停止函数和 `WaitBillingRefunds` 不要合并回来，否则会有两套写库、两套等退款；上游给 `batchDelta` 加字段时，同时加进 `mergeBatchDelta` 和 `model/user.go` 的 `batchedUserDeltas`。上游改了这几个函数时，保留「一行一条语句、不包默认事务」「结果不明的语句不重复执行」「数据库出错不当成没有订阅」「退款做完才退出」四点 |
| 新文件 `setting/operation_setting/group_access_setting.go`、`model/group_access.go`、`service/group_access.go`、`middleware/group_access.go`，以及 `middleware/auth.go`、`middleware/distributor.go`、`service/group.go`、`controller/{group,pricing,token,option}.go`、`model/{option,user_cache}.go`、`constant/context_key.go`、`i18n/` 里的小钩子 | 分组充值门槛 + 白名单（见第八节）；规则的 `starts_at` / `ends_at`（`TopupWindow`，见第八节「新充值活动」）只算这段时间到账的充值，活动时间的缓存键里带着全部累计金额，所以每次到账后 `InvalidateUserTopupTotalCache` 只清两个键就够，测试是 `TestNewTopupActivityCountsOnlyTheTopupsOfItsTime` |
| `web/src/features/system-settings/billing/group-access-*`、`features/keys/*`、`features/pricing/*`，新文件 `web/src/lib/topup-window.ts`、`web/src/features/system-settings/billing/topup-phase-badge.tsx` | 分组充值门槛的后台设置页、令牌分组锁定显示、模型广场门槛标记；新充值活动的时间和状态（与第三十一节的充值活动共用） |
| `web/src/components/layout/components/public-header.tsx` | 手机端首页顶栏直接显示「模型广场」和公告铃铛；平板横屏后不再锁死页面滚动 |
| `model/topup.go` | 重复补单不再给用户 0 记日志。Creem 订单按额度原样入账这一处，1.0 起用上游自己的 `creditedQuota()` |
| `middleware/task_plugin.go`、`relay/relay_task.go`、`relay/mjproxy_handler.go` | 基于旧任务的续作/放大请求也受分组准入限制 |
| 新文件 `model/channel_quota_limit.go`、`controller/channel_quota_limit.go`，以及 `model/{main,channel,channel_cache,ability}.go`、`service/channel_select.go`、`controller/relay.go`、`router/channel-router.go`、`i18n/` 里的小钩子；前端 `web/src/features/channels/*` | 渠道限额（见第十节）；新增 `channel_quota_limits` 表 |
| 新文件 `setting/operation_setting/group_billing_setting.go`、`service/free_group.go`，以及 `service/{billing,quota,task_billing}.go`、`controller/pricing.go`、`model/option.go` 里的小钩子；前端 `features/system-settings/billing`、`features/pricing`、`features/usage-logs` | 不扣费（免费）分组（见第十一节） |
| `model/model_pricing_conversion.go`（`ConvertAllModelPricing`）、`controller/model_pricing_config.go`、`router/api-router.go`、`pkg/billingexpr/fixed.go`、`model/pricing.go`；前端 `features/model-pricing`、`features/system-settings/models`、`features/pricing` | 一键把旧定价全部转为计费表达式；修复编辑器把占位表达式 `p * 0 + c * 0` 存成 $0 计费；按次表达式在模型广场归入「按次计费」（见第十二节） |
| 新文件 `relay/helper/keepalive_writer.go`，以及 `controller/relay.go`（安装保活写出器、出错时按已提交的格式写错误）、`relay/channel/api_request.go`、`relay/channel/providerplugin/stream.go`（rc.51 起）与 `relay/helper/stream_scanner.go`（装了写出器时跳过旧的 ping；`keepAliveWriterOf` 沿 `Unwrap` 穿过前面包着的 writer 找保活写出器）、`setting/operation_setting/general_setting.go`、`model/option.go`、`controller/plugin_protocol{,_image}.go`（插件同步任务）；前端 `features/system-settings/models/global-settings-card.tsx` | 长请求保活：流式按客户端协议发心跳（Claude 发 `event: ping`，Responses 在第一个事件之后发 `event: keepalive`，其余发 `: PING`）、非流式发前导换行，只发过心跳时仍可重试（见第十三节） |
| `relay/channel/api_request.go`（`DoApiRequest` / `DoFormRequest` 用 `http.NewRequestWithContext`）、`relay/channel/providerplugin/chain.go`（rc.51 起，provider 插件转换路由的 `sendStep` 同样用 `http.NewRequestWithContext(c.Request.Context(), …)`）、`service/relay_error.go`（`ClientGone`，`DecideRelayRetry` 的 `client_gone`）、`service/request_policy.go`、`controller/relay.go`（客户端已断开时不调用 `processChannelError`）、`relay/helper/stream_scanner.go`（读上游出错时先看客户端是否已断开）、`relay/responses_websocket.go`（WebSocket 连接上游失败时同样跳过 `ProcessChannelError`）、`relay/channel/{ollama/stream.go,coze/relay-coze.go,zhipu/relay-zhipu.go,cloudflare/relay_cloudflare.go,openai/audio.go}`（自己读上游的处理器：客户端断开后按已收到的文本结算、不记 ERR，TTS 非流式退款）；前端 `features/system-settings/request-policies/policy-label.ts` | 客户端断开时取消上游请求，不重试、不算渠道错误、退还预扣额度（见第十三节） |
| 新文件 `setting/operation_setting/model_square_setting.go`，以及 `controller/pricing.go`（`model_square` 字段）、`model/option.go`、`model/pricing_default.go`（按名称识别供应商的有序规则、供应商别名）、`controller/model_square_option.go`、`router/api-router.go` 与 `middleware/access_token_routes.go`（`PUT /api/option/model_square`）；前端 `features/pricing/lib/model-variants.ts`、`lib/model-name-fold.ts`、`lib/model-family.ts`、`lib/filters.ts`、`hooks/use-filters.ts`、`model-family*.tsx`、`model-variant-list.tsx`、`pricing-family-cells.tsx`、`components/pricing-sidebar.tsx`、`components/pricing-toolbar.tsx`、`features/system-settings/models/model-square-*`、`features/system-settings/api.ts` 与 `hooks/use-update-option.ts` | 模型广场按基础模型合并变体（见第十四节）；rc.51 起系列卡片、线路价格、分组价格和缓存价格列都先经上游的 `withBasePricing`，普通请求按模型价格计费的模型（`ordinary_pricing`）显示和单模型卡片一样的价格；合并版本号写法和带日期的快照、左侧筛选项开关、设置一次保存、按名称识别供应商（见第十四节）。rc.52 起上游也有一个同名的 `model_square_setting.go`（推荐排序 `sort_mode` / `sort_metric` / `sort_days` / `sort_models`），两边合成一个结构：显示设置照旧由 `IsModelSquareOptionKey` 和 `PUT /api/option/model_square` 处理，排序设置走上游的通用配置和 `PUT /api/option/`；`/api/pricing` 同时返回 `model_square` 和上游的 `model_order`，系列卡片由 `lib/model-family.ts` 的 `sortModelFamilies` 按 `model_order` 排序 |
| `pluginkit/host.go`（rc.52 起上游拆出的 `pluginkit` 模块） | `newAPIReservedKeys`（插件 key 不能使用的路径第一段）加了 `"ai"`：定制版的 NovelAI 原生接口 `/ai/generate-image` 等占用了 `/ai`。`router` 包的 `TestNewAPIReservedKeysMatchHostRoutes` 检查这个列表和全部路由的第一段一致，定制版以后新增顶层路由时同样要加进去 |
| `web/src/features/home/components/sections/hero.tsx` | 首页按钮：登录后显示「前往仪表盘 / 模型广场 / 文档」 |
| `web/src/lib/{chunk-load-error,stale-bundle}.ts`、`features/errors/general-error.tsx`、`i18n/config.ts`、`main.tsx`、`lib/http-client.ts`、`rsbuild.config.ts` | 前端自愈刷新、新版本提示、语言包懒加载（见第六节） |
| 新文件 `web/src/features/system-settings/*/section-meta.ts`（8 个设置页各一个）、`features/system-settings/utils/section-meta.ts`、`web/src/lib/build-version-meta.ts`，以及 `features/system-settings/utils/section-registry.ts`、`web/src/routes/_authenticated/system-settings/` 下的 15 个路由文件（`request-policies/index.tsx` 只做跳转，不引用注册表，没有改）、`components/layout/config/system-settings.config.ts`、`lib/build-metadata.ts`、`rsbuild.config.ts`（`splitChunks` 含 `console-kit` / `console-table` 两组、`runtimeChunk`、`html.meta`）、新文件 `web/scripts/console-chunks.{mjs,d.mts}` | 系统设置代码不进首屏（见第六节）：路由守卫和侧栏只引用各设置页的 `section-meta.ts`。上游给某个设置页的 `section-registry.tsx` 增删或调整分区时，同步改旁边的 `section-meta.ts`，`section-meta.test.tsx` 会检查两者的分区 id、顺序、默认分区和侧栏链接是否一致；路由文件或侧栏重新引用 `section-registry` 时测试会失败。构建版本号写在 `index.html` 的 `<meta name="new-api-version">` 里（写入前做 HTML 转义），不再编进 JS。控制台页面共用的界面组件和数据表格由 `console-kit`、`console-table` 两组单独成块，只在控制台的 chunk 之间共用：`scripts/console-chunks.mjs` 按 TanStack Router 代码分割的路由文件（`src/routes/_authenticated/` 下的 `?tsr-split=`）判断哪些 chunk 属于控制台，上游调整路由目录或代码分割方式时用 `scripts/__tests__/console-chunks.test.ts` 和构建结果确认这两个文件仍然生成 |
| 新文件 `web/src/lib/route-chunk-prefetch.ts`、`web/src/features/auth/hooks/use-post-login-prefetch.ts`，以及 `features/auth/{sign-in,sign-up}/index.tsx`、`features/auth/lib/auth-redirect.ts`（`DEFAULT_AUTH_REDIRECT`）、`features/auth/hooks/use-auth-redirect.ts`、`web/src/routes/(auth)/sign-in.tsx` | 登录页和注册页空闲时预取登录后要进入的页面的代码（见第二十节第 9 条）：用路由器的 `loadRouteChunk` 只下载这些页面的 chunk，不运行路由的 `beforeLoad` 和 `loader`，不发接口请求。上游改登录页、注册页或登录跳转 hook 时保留 `usePostLoginPrefetch`；不要换成 `router.preloadRoute` 或悬停预加载，它们会运行守卫和 loader（会话检查、接口请求）。`src/lib/__tests__/route-chunk-prefetch.test.ts` 和 `src/features/auth/hooks/__tests__/use-post-login-prefetch.test.tsx` 覆盖；只做跳转的分区首页（如默认进入的 `/dashboard`）靠旁边的 `$section` 路由找到要预取的页面，上游给数据看板的路由改名或给 `dashboard/index.tsx` 加了页面时，前一个测试（或类型检查）会失败，这时按新的路由调整 `route-chunk-prefetch.ts` 和这个测试 |
| `.github/workflows/ci.yml`、`web/vitest.config.ts` | `ci.yml`：上游 1.0 起先看前端有没有改动，再把前端测试分成两份跑；定制的是 `frontend` 作业的 `timeout-minutes: 20`（上游 10 分钟在较慢的 GitHub runner 上跑不完），和「Compare the merge result with its base」里多出来的 Go 文件（前端测试会读这些文件里的常量，漏了就不跑测试）。`vitest.config.ts`：`include` 里的 `scripts/__tests__`；`forkTests` 里定制版的测试文件，会替换 `window.location` 或改时区的新测试也要加进去；写在最外层的 `vmMemoryLimit`（写在 `projects` 里不起作用，没有它整套测试会因内存不足被杀掉） |
| `middleware/rate-limit.go`（`AuthRefreshRateLimit`、Redis 出错时的内存回退与限频日志）、`common/{constants,init}.go`、`router/api-router.go`（刷新路由）、`common/log_text.zh-CN.json` | 刷新登录状态单独限流 `AUTH_REFRESH_RATE_LIMIT*`；Redis 出错时 API 与按用户限流改用内存计数 `RATE_LIMIT_REDIS_FAILURE`（见第六节、第二十节） |
| `model/utils.go`（`InitBatchUpdater`、`addWalletUsageDebitRecord`、`addWalletRefundRecord`）、`model/shutdown_save.go`（`SaveUsageDuringShutdown`）、`main.go`（`accountingShutdown`、`shutdownAccounting`、读 `BATCH_UPDATE_ENABLED`） | 停机前写入批量更新中尚未落库的额度变化（见第二十节第 5 条、第四十四节）。钱包的扣费和退款要经过两个 `addWallet…Record`，直接用 `addNewRecord` 会让限期奖励的账出错。停机的外层是上游的 `httpAccountingDrain` 和 `shutdownAccounting`，里面用定制的 `DrainServer`、`WaitForBilling`、`SaveUsageDuringShutdown`；三段时间 9、6、10 秒加上详细日志的 3 秒，要小于 `stop_grace_period` 减 `SHUTDOWN_TIMEOUT_SECONDS`，不要换成上游的 15、5、30 秒。`BATCH_UPDATE_ENABLED` 只能在 `main.go` 里读：放回上游的 `common/init.go`，`outage-refund`、`empty-refund`、`invite-commission` 这些命令的改动会排队，命令一结束就丢了 |
| `model/log.go`（`createLog` 用 `SkipDefaultTransaction`） | 写使用日志不再包默认事务，每个中转请求少 3 次数据库往返 |
| `model/usedata.go`（`SaveQuotaDataCache`、`increaseQuotaData`、`quotaDataSaveLock`），测试加在上游的 `model/usedata_flow_test.go` 末尾（`TestSaveQuotaDataCacheDatabaseMatrix`，上游实现原样保留为 `saveQuotaDataCacheUpstream`） | 保存看板数据（`quota_data`）不再挡住计费请求。1.0 以前的上游每隔「数据看板更新间隔」（`DataExportInterval`，默认 5 分钟）保存一次，整个保存期间都持有 `CacheQuotaDataLock`，逐个键先 SELECT，再 UPDATE 或 INSERT，写语句各包一个 gorm 默认事务（多出 BEGIN、COMMIT 两次往返）；而每个计费请求结束时（`RecordConsumeLog`、任务计费，渠道测试也会调用）都要在这把锁下执行 `LogQuotaData`。数据库往返时间长时一次保存要几十秒，这期间结束的计费请求全都停在处理函数末尾（流式客户端迟迟收不到流的结尾，连接也一直占着）。现在保存先在锁下取走整个缓存、换上空的，再不持有这把锁写库（取走的条目只有保存在用，`LogQuotaData` 每次新建条目，只合并到当前缓存里的条目）；另加 `quotaDataSaveLock`，让定时保存和停机前的保存（`main.go`）不同时写，否则两边可能都没找到某个键的行、各插入一行，之后每次保存都会加到两行上；这把锁要从取走缓存一直持有到写完，不能只锁 INSERT（一次保存的 UPDATE 没找到行、还没 INSERT 时，另一次保存的 UPDATE 也找不到行）。每个键先执行原来的 UPDATE（条件和增量不变，一个键有多行时每行都加，和上游一样），没有匹配到行才 INSERT，去掉了 SELECT，两条都不包默认事务：已有的键 1 条语句，新键 2 条（上游各是 2 条，写语句外面还有 BEGIN、COMMIT）。是否匹配到行看 `RowsAffected`：MySQL 驱动默认（DSN 没有 `clientFoundRows=true`）返回实际改变的行数，PostgreSQL 和 SQLite 返回匹配的行数；缓存条目的 `count` 至少是 1，匹配到的行一定会改变，所以三种数据库结果一致（带 `clientFoundRows=true` 也一样）。出错时：肯定没写进去的留到下次再写（最多留一天），结果不明的记日志并丢弃，也不接着 INSERT（见第四十四节）。1.0 起上游自己也先换缓存、先 UPDATE 后 INSERT，定时器用它的 `StartQuotaDataUpdater`；定制的仍多出：出错时的处理、几个键同时写、不包默认事务。日志 `updating dashboard data...`、`increaseQuotaData error` 没有了，`saved dashboard data, %d records` 只在真的存进去时才写；表结构、索引、缓存的键和看板读取的数据都不变。合并上游时：上游若改了 `SaveQuotaDataCache` 或 `increaseQuotaData`，先把上游的新写法照抄进测试里的 `saveQuotaDataCacheUpstream`，再把同样的改动（新列、新增量、新条件）放进这里的 UPDATE/INSERT，保留「锁下换缓存、锁外写库、`quotaDataSaveLock`、先 UPDATE 后 INSERT、不包默认事务、UPDATE 出错不 INSERT」；上游若改了 `LogQuotaData` 或缓存的键，确认它仍然每次新建条目、只改当前缓存里的条目。`TestSaveQuotaDataCacheDatabaseMatrix` 的五个子测试必须通过：`rows match upstream`（几轮记录和保存——已有的键、新键、一个键两行、旧数据的空维度行、不同节点/小时/令牌/渠道/分组——之后的全部行和看板汇总与上游实现相同）、`statements per key`（已有的键只有 UPDATE，新键 UPDATE 加 INSERT，都不在事务里）、`billed requests do not wait for a save`（保存卡在数据库语句里时 `LogQuotaData` 立即返回）、`failed update does not insert`（UPDATE 出错时不插入，这个键的增量丢弃）、`saves write one at a time`（第一次保存停在一个新键的 UPDATE 时和停在它的 INSERT 时，`quotaDataSaveLock` 都占着、第二次保存开始不了；两次保存后这个键只有一行，两次的增量都在）。测试默认用 SQLite，设置 `TEST_MYSQL_DSN` / `TEST_POSTGRES_DSN`（指向没有 `quota_data` 表的测试库，测试会建表、结束时删除）时也在 MySQL、PostgreSQL 上跑，已在 MySQL 8.0、5.7 和 PostgreSQL 16、9.6 上通过 |
| `model/channel_quota_limit.go`（`channelQuotaLimits` 改为原子快照 + 单个后台刷新 + 刷新期间本地写入保留） | 渠道限额快照不再在选渠道路径上同步查库 |
| `service/rankings.go`（`rankingBuilds` singleflight、`buildRankings` 包变量、`rankingFirstWait`）；rc.52 起还有 `service/model_square_order.go`（`modelUsageLoads` singleflight、`loadModelUsageTotals` 包变量、`lastModelUsageTotals`） | 排行榜同一时间只构建一次，有旧数据就先返回旧数据再后台重建；模型广场排序用的用量（公开的 `/api/pricing` 每次访问都要）只在后台读，访客从不等它。见第四十六节 |
| 新文件 `model/enabled_models_cache.go`，以及 `model/channel_cache.go`（重载时建快照；快照从渠道算出来，不读 `abilities` 表，见第四十二节）、`model/model_pricing_config.go`（`GetModelPricingIssues`，1.0 起经 `currentPricingScopes` 取渠道绑定）、`service/group.go`（`GetGroupsEnabledModelsCached`）、`controller/user.go`（`GetUserModels`） | 可用模型列表与定价问题检查在开启内存缓存时读渠道缓存；`/v1/models` 等其他调用不变 |
| 新文件 `model/save_retry.go`（`runSave`：一次保存一个事务，死锁和断线自动重试，提交时断线先查有没有存上；`runSavePart`：批量操作的一份；哪个错误是什么意思只在 `model/write_outcome.go` 里判断，不要在这里另写一份）、`model/channel_save.go`（渠道的所有写入）、`model/channel_cache_update.go`（只更新改动的渠道、后台整表刷新）、`web/src/features/channels/lib/confirm-save.ts`，以及 `model/channel.go`（`Insert`、`Update`、`Delete`、`BatchInsertChannels`、`BatchDeleteChannels`、`UpdateChannelStatus`、`EnableChannelByTag`、`DisableChannelByTag`、`EditChannelByTag`、`BatchSetChannelTag` 等改成调用 `channel_save.go`；`group` 列 `varchar(1024)`）、`model/ability.go`（`syncAbilities` 只写差别，`FixAbility` 不再清空表；上游的 `AddAbilities`、`UpdateAbilities` 这类「先删再加」的写法**不要合并回来**）、`model/channel_cache.go`、`model/enabled_models_cache.go`、`model/task_model_alias.go`、`model/pricing.go`（开着内存缓存时从渠道算，不读 `abilities`）、`model/channel_plugin_credential.go`（`UpdateChannelLocked` 等，不再返回 `ErrChannelKeyChanged`；这个错误只给上游的 `controller/plugin_read.go` 用）、`model/{channel_priority,task_plugin,model_meta,system_sync_task,audit_log}.go`、`model/main.go`（`migrateChannelGroupLength`）、`main.go`（渠道同步失败时下次再试）、`controller/{channel,channel_priority,channel_upstream_update,codex_usage,provider_plugin,task_plugin}.go`、`service/{codex_channel_models,codex_credential_refresh,codex_credential_refresh_task,provider_plugin,provider_plugin_scheduled}.go`、`router/channel-router.go`（`GET`、`DELETE /api/channel/save/:save_id`，撤回另有 `POST /api/channel/save/:save_id/withdraw`，网页用它）、`model/system_task.go`（`channel_save_withdrawn`）、`web/src/features/channels/{api.ts,lib/channel-actions.ts,lib/channel-form.ts,lib/channel-field-update.ts,hooks/use-channel-mutate-form.ts,components/{channels-table,channels-columns,data-table-bulk-actions}.tsx}` 和几个弹窗、`web/src/lib/http-client.ts`（改动得到回答以后，相同的读取另发一次，不再并入改动之前发出的那次）、`web/src/lib/query-client.ts`（页面上已有数据时，刷新失败不跳错误页）、`web/src/components/multi-select.tsx`（回车选中输入的内容，不提交表单）；测试 `model/channel_save_test.go`、`TestChannelSaveAnswersMatchTheDatabase`、`channel-field-update.test.ts`、`list-saves.test.tsx`、`slow-read.test.ts`、`query-client.test.ts` | 渠道保存快、存得完整、说得清楚（第四十二节）。上游新增写渠道或 `abilities` 的代码时，要改成走 `channel_save.go`，否则内存和其他节点不会更新（1.0 的 `RecoverAutoDisabledChannel` 就是这样改写的：锁住这一行，仍是自动禁用才恢复）；**`UpdateChannelLocked` 自己会拿轮询锁**，上游代码在调用它之前先 `GetChannelPollingLock(…).Lock()` 的（1.0 的 `service/provider_plugin.go`）必须去掉，否则没开内存缓存时会死锁；上游给 `AbilityWithChannel` 加从渠道读的字段时，`model/ability.go` 的 `cachedEnabledAbilities` 也要填；`GetRandomSatisfiedChannel` 用上游一次遍历的写法，保留 `dropQuotaExhaustedChannels` 和按 `freeKeyExhausted` 再筛一次；测试 `TestSavedChannelsInMemoryMatchAReload` 比较「只更新改动」和「整表重读」的结果 |
| `model/perf_metric.go`（`GetRecentPerfMetricStatusBuckets`（原名 `GetRecentPerfMetricSuccessHours`）、`GetPerfMetricsSummaryBuckets` 取代上游的 `GetRecentPerfMetricSuccessBuckets`、`GetPerfMetricsSummaryBucketsAll`，另有 `perfMetricListSize`、`perfMetricSummaryDB`、`shortSQLLogger`）、`pkg/perf_metrics/metrics.go`（`QuerySummaryAll` 拆出带当前时间参数的 `querySummaryAll`）、`controller/perf_metrics.go`（公开的 `GetPerfMetricsSummary` 改用 `QuerySummaryAllCached`，`getPerfMetricsSummary` 多一个查询函数参数），新文件 `pkg/perf_metrics/summary_cache.go`；测试集中在新文件 `pkg/perf_metrics/summary_test.go`，另在 `controller/model_list_test.go` 加 `TestPerfMetricsSummaryServesRepeatsFromMemory` | 模型广场的性能汇总（`/api/perf-metrics/summary` 带最多 50 个 `recent_model`）固定两条 SQL：上游每个请求的模型各查一次近 7 天的状态历史，再按其中最早的小时读全部模型的分桶，约 190 个模型时线上每次 2–3 秒。现在状态历史是一条 UNION ALL（每个模型一个子查询，条件与上游相同，名字照旧用 `model_name = ?` 匹配；汇总粒度原来与上游一样按小时、`LIMIT 24`，2026-12 起改为配置的分桶大小、`LIMIT 72`，分桶表达式里的秒数直接写进 SQL 文本，不用绑定参数——SELECT 和 GROUP BY 里是两个占位符时，MySQL 的 `ONLY_FULL_GROUP_BY` 和 PostgreSQL 都不认为是同一个表达式而报错，见第三十节），分桶是窗口内全部模型加上请求的模型从各自读到的最早一小时到窗口开始之间（两部分 UNION ALL，时间不重叠）；不用窗口函数，MySQL 5.7 也能跑。改为 5 分钟一根之前，结果与上游的实现逐字节相同，只有请求数相同的模型改为按名称排序（上游按 map 顺序随机）；现在状态条的粒度和根数是定制的（见下一行），参照实现跟着改。MySQL 的排序规则不区分大小写（5.7 还忽略末尾空格），同一分桶里存了 `chat-pro`、`Chat-Pro` 这样几种写法时会合成一个分桶，名字取先读到的那行；上游按时间索引读，总是最早写入（id 最小）的那行，第二部分改走模型索引，所以显式用 `MIN(id)` 回表取这行的名字，结果仍与上游相同。两个列表补齐到 10、25、50 个（补上的查空时间范围），每组分组、每种分桶大小最多 7 种 SQL 文本，MySQL/SQLite 的预处理语句不再随模型数增多；两条语句用 `Raw(...).Find`（`Scan` 记日志时会填入参数值），慢查询日志只记前 1 KB（DEBUG 时完整）。公开接口再加一层 30 秒的内存缓存：同样的分桶大小和状态窗口、同一组允许的分组（不计顺序）共用结果，小时数和模型名不影响（2026-12 前它们也在键里，见本行末尾），分组不同绝不共用，同时到达的只读一次，最多 64 份；看板的 `/api/data/perf-metrics/summary` 不带模型、不经缓存，仍是一条语句。按线上形状造的数据（215 个模型、三个分组、30 天）上一个批次的耗时，按小时分桶是不带状态序列的汇总的 1.7–3 倍（上游 7.7–11.7 倍），按 5 分钟分桶是 1.2–2 倍（PostgreSQL 开着 JIT 时 50 个模型约 4.3 倍，见下；上游 7–17 倍）；线上只能测不带状态序列的调用（线上站点热缓存时服务端约 0.15 秒），乘上这个倍数就是缓存未命中时的预期耗时。改为 5 分钟一根、最多 72 根后在同样形状的 5 分钟数据上又量了一次（50 个请求的模型、`hours=6`、缓存未命中的整个汇总）：SQLite 3.50 约 0.30 秒、MySQL 8.0 约 0.67 秒、PostgreSQL 16 约 0.40 秒；同样的数据在「1 小时」设置下要读 72 个小时，MySQL 约 1.06 秒、PostgreSQL 约 0.49 秒、SQLite 约 0.47 秒。PostgreSQL 11 及以上开着 JIT 时，按 5 分钟分桶、50 个模型的状态历史语句估算代价超过 `jit_above_cost`，会先做约 0.3 秒的 JIT 编译（执行本身约 20 ms），这样的部署可以给应用的数据库用户设 `jit = off` 或调高 `jit_above_cost`；MySQL、SQLite 和按小时分桶不受影响。上游改这两个查询函数、`QuerySummaryAll`，或它用到的热桶合并、`statusSeries`（原 `recentSuccessSeries`）、`queryWindow` 时：先把上游的新规则按原来的写法（每个模型一条查询）改进测试里的 `querySummaryAllReference` 和它的两个查询函数（参照实现同样带分桶大小、取最新 72 根，2026-12 起还带状态窗口，见第三十节），再相应改 `querySummaryAll`；`TestQuerySummaryAllMatchesReference`（固定种子的随机数据与请求，逐字节比对整个结果）、`TestQuerySummaryAllCollationEqualSpellings`（几种写法各占一个分组，MySQL 上走模型索引时比对）、`TestQuerySummaryAllStatementCount`（50 个模型 2 条语句、看板 1 条、没有允许的分组 0 条）、`TestQuerySummaryAllStatementTexts`（1 到 50 个模型最多 7 种 SQL 文本）和 `TestQuerySummaryAllSlowLogLines`（慢日志每行不超过约 1.4 KB、不带参数值）必须通过；上游若仍是每个模型一条查询，合并时保留这里的两条。上游改 `controller/perf_metrics.go` 时保留公开接口走 `QuerySummaryAllCached`、看板走 `QuerySummaryAll`，`controller/model_list_test.go` 里的 `TestPerfMetricsSummaryServesRepeatsFromMemory` 会检查，合并上游的这个测试文件时保留它；上游若改了汇总的参数，缓存的键（`newSummaryCacheKey`）要包含会改变公开结果的新参数。这些测试默认用 SQLite，设置 `TEST_PERF_MYSQL_DSN` / `TEST_PERF_POSTGRES_DSN`（指向独立的测试库，`perf_metrics` 表会被重建）时也在 MySQL、PostgreSQL 上跑，已在 MySQL 8.0、5.7 和 PostgreSQL 17、9.6 上通过；上面的耗时是一次性测量，计时代码不放进仓库。`pkg/perf_metrics/metrics.go` 另有两处更早的定制：`RecordRelayResult` 对整段输出的流（`PerformanceWholeOutput`）按整个请求计算吞吐，`Record` 在返回前读取 Redis 开关和客户端（`recordRedis` 多一个参数），分别由 `TestRecordRelayResultThroughputWindow` 和 `record_redis_switch_test.go` 检查。2026-12「状态条拉满」（见第三十节）：`pkg/perf_metrics/metrics.go` 新增 `statusPointGrid`（状态点 = 能把状态窗口放进最多 72 个点的最小整数个分桶），`statusWindowStart` 名字和参数不变、改为返回这个网格的窗口开始；公开接口（`QuerySummaryAllCached`）改走新函数 `queryStatusSummary`：所有模型（不只是请求的模型）都只统计状态窗口，`hours` 不影响结果，`window_start` 是窗口开始；只有 1 条语句，由 `model/perf_metric.go` 的新函数 `GetPerfMetricStatusPoints` 在数据库里就按状态点合并（`GROUP BY` 模型和点），每个模型最多返回 72 行，长窗口、细分桶时不会把几十万行读进内存；旧页面带的 `recent_model` 由 `SummaryAllResult.withSeriesOf` 从同一份结果里取序列，不再查库，所以缓存键（`newSummaryCacheKey`）只有数据库句柄、分桶大小、窗口和分组，换小时数或模型名绕不过缓存；缓存从读完时起算 30 秒，读得慢的按读取耗时的 20 倍保留、最多 5 分钟（`summaryCacheTTL`、`summaryCacheReadFactor`、`summaryCacheMaxTTL`）。MySQL 上按名字的字节分组（`CAST(model_name AS BINARY)`，比按排序规则比较快一倍），并用 `COLLATION(model_name)` 判断列的排序规则是否不分大小写：是的话只差大小写（或末尾空格）的写法共用同一行，合并成一个模型、每种写法都给合并后的数字和序列，返回 `model_names_ignore_case: true`，前端据此给没有存过的写法找数据。看板的 `QuerySummaryAll` / `querySummaryAll` 不变，仍按 `hours` 统计，带模型名时两条语句。`GetRecentPerfMetricStatusBuckets` 只把参数 `bucketSeconds` 改名 `pointSeconds`，写进 SQL 的秒数改为状态点长度（两个函数共用 `perfMetricStatusPointSQL`；每种分桶大小和窗口一个，文本仍然很少），窗口里的点从不超过 72 个，所以不会再截掉窗口里的数据。测试：`TestStatusPointGrid`、`TestQuerySummaryAllPipelineVector`（与前端 `status-bars.test.tsx` 共用的 V-GRID / V-START / V-PIPE 向量）；`TestQuerySummaryAllMatchesReference` 对公开页另用一个逐行读取、在内存里汇总的参照实现 `queryStatusSummaryReference`；`TestQueryStatusSummaryReadsStatusPoints`（一周的 1 分钟桶：1 条语句、每个模型最多 72 行）、`TestQueryStatusSummaryEqualSpellings`（`Chat-Pro` / `chat-pro` 轮流先写，MySQL 上两种写法都有全部 72 点；区分大小写的列和其他数据库上仍是两个模型）、`TestQuerySummaryAllCachedSharesOnlyEqualRequests`（换小时数、模型名都是 0 条语句）、`TestQuerySummaryAllCachedKeepsSlowReadings`；已在 SQLite 3.50、MySQL 8.0.46、5.7.44 和 PostgreSQL 16.16、9.6.24 上通过。合并上游时保留 `statusPointGrid`、`queryStatusSummary` 和公开接口走它、`GetPerfMetricStatusPoints` 在 SQL 里合并 |
| `web/index.html`（启动外壳、看门狗脚本、noscript）、`web/rsbuild.config.ts`（`html.tags` 把应用样式表放到 body 末尾、启动外壳之后）、`web/src/main.tsx`、新文件 `web/src/lib/boot.ts`、`web/src/routes/__root.tsx`、`web/src/lib/status-query.ts`、`web/src/features/setup/api.ts`、`web/src/features/home/hooks/use-home-page-content.ts`、`main.go`（`InjectUmamiAnalytics` 注入的统计脚本用 `async`） | 首屏不再白屏、老浏览器提示、语言包最多等 10 秒、setup 从 `/api/status` 判断、首页内容先用缓存、umami 统计脚本不再挡住页面启动（见第二十节） |
| `web/src/lib/auth-session.ts`、`web/src/routes/_authenticated/route.tsx`、`web/src/features/errors/general-error.tsx`、`web/src/lib/server-error-message.ts`、`web/src/lib/query-client.ts`、`web/src/features/usage-logs/components/usage-logs-table.tsx`（加载失败时显示原因和「重试」；同一文件还有第二十一节的「10000+」）和 `usage-logs-mobile-card.tsx`（手机上的「重试」按钮 `emptyAction`）；带 `meta: { errorPage: false }` 的可选查询：`web/src/lib/status-query.ts`（状态）、`web/src/hooks/use-notifications.ts`（公告）、`web/src/features/dashboard/components/overview/performance-health-panel.tsx` 和 `dashboard/components/models/performance-overview.tsx`（性能面板）、`web/src/features/system-settings/models/pricing-issues.ts`（定价问题角标）、`usage-logs-table.tsx` 里决定是否显示计费来源列的套餐查询、`web/src/features/pricing/components/{model-card-grid,model-details,model-details-performance}.tsx`（模型广场的性能数据） | 刷新临时失败时不误退出登录、429 本地化提示、可选查询失败不跳错误页、请求重试策略、日志表加载失败可重试（日志接口直接返回 HTTP 500 时照旧跳错误页，见第二十节第 9 条）。上游改这些可选查询时保留 `errorPage: false`；标记丢了 `src/lib/__tests__/query-client.test.ts`、`src/lib/__tests__/optional-query-error-page.test.tsx`、`features/pricing/__tests__/perf-metrics-error-page.test.tsx` 或 `features/usage-logs/__tests__/logs-error-state.test.tsx` 会失败 |
| 新文件 `web/src/lib/{idle-prefetch,lazy-with-retry}.ts`、`web/src/hooks/use-intent-prefetch.ts`、`web/src/components/{lazy-chunk-boundary,lazy-dialog}.tsx`、`web/src/test-utils/static-import-graph.ts`；模型广场 `web/src/features/pricing/{index.tsx,api.ts}`、`hooks/{use-pricing-data,use-pricing-access-redirect}.ts`、`lib/{model-details-chunks,model-details-tab-chunks}.ts`、`components/index.ts`（不再导出详情组件）、`components/{model-details,model-details-api,model-details-performance}.tsx` 和新文件 `components/{model-details-drawer,model-details-lazy,model-details-code-sample,model-details-skeleton,pricing-load-error}.tsx`、`web/src/lib/{nav-modules,status-query}.ts`（`getModuleAccessForPageGuard`、`fetchStatusForGuard`）、`web/src/routes/pricing/`；渠道列表 `web/src/features/channels/components/{channels-dialogs,channels-columns,channels-primary-buttons,data-table-row-actions}.tsx`、`features/channels/index.tsx`、新文件 `features/channels/lib/channel-dialog-chunks.ts` | 模型广场的详情抽屉、性能图表（VChart）和代码示例（CodeMirror）按需加载；价格加载失败时显示原因和「重试」，不再显示 0 个模型（价格查询 `errorPage: false`）；模型广场的守卫最多等 `/api/status` 3 秒，拿不到时按状态快照或默认值决定，不再把访客送回首页；未登录访客的 `/api/pricing` 返回 401/403 时直接转到登录页或首页。渠道列表的弹窗和抽屉第一次打开时才下载；这些部分用 `lazyWithRetry` 而不是 `React.lazy` 创建，一次加载失败后再次打开（或点提示里的「重试」）会重新下载，上游新增这类按需加载的部分时同样用它。已登录访客的 401 不跳登录页，留在页面上显示加载失败和「重试」。详情标签页和数据看板分区标签在指针或焦点停留 200 ms 后才预取，省流量模式下不预取。上游改 `channels-dialogs.tsx`、`channels-columns.tsx` 或模型详情时保留按需加载：`src/features/channels/components/__tests__/channels-chunks.test.ts` 和 `src/features/pricing/__tests__/model-details-chunks.test.ts` 会在这些模块又被直接导入时失败 |
| `web/src/features/{channels,models,subscriptions,dashboard,usage-logs}/api.ts`、`features/{keys,redemption-codes,users}/api.ts`（删除接口去掉结尾斜杠），守卫测试 `src/lib/__tests__/api-collection-paths.test.ts` | 列表接口带结尾斜杠，省掉 301/307 跳转；删除令牌、兑换码、用户时不再多一次 307。上游新增或改了这些接口的路径时跑一下守卫测试；上游的测试里写成 `/api/channel` 的要改成 `/api/channel/` |
| 新文件 `web/scripts/slim-locale.mjs`（及 `.d.mts`）、`web/rsbuild.config.ts`（只在生产构建时加的内联插件） | 生产构建的英文语言包去掉键和值相同的条目，`en.json` 源文件和开发模式不变；`src/i18n/__tests__/slim-en.test.ts` 检查 7 种语言的翻译结果不变。上游改了 `rsbuild.config.ts` 时保留这个插件 |
| 新文件 `web/src/components/lazy-markdown.tsx`、`web/src/components/markdown-loader.ts`，以及 `components/rich-content.tsx`、`components/notification-popover.tsx`、`features/dashboard/components/overview/faq-panel.tsx`、`features/home/hooks/use-home-page-content.ts` | KaTeX/marked 只在显示 Markdown 时才下载（铃铛在悬停、聚焦或按下时提前加载，首页内容是 Markdown 时也提前加载）；分块加载失败先自动刷新一次，其他错误按纯文本显示 |
| 新文件 `web/src/components/react-icon-presets.ts`、`components/react-icon-by-name.tsx` | 支付方式的四个预置图标（支付宝、微信、Stripe、信用卡）用 react-icons 自带的图标数据直接生成，钱包页不再下载整个 `si`、`lu` 图标包；其他图标名照旧按需加载整包。升级 react-icons 后跑 `src/components/__tests__/react-icon-by-name.test.tsx`（逐个对比图标包里的同名组件） |
| `web/src/lib/motion.ts` | 页面切换动画去掉整页 `blur()` 滤镜，只保留淡入和小位移 |
| `web/src/features/usage-logs/lib/format.ts`（`getLogOther`），以及日志列、手机卡片、详情弹窗和 `usage-logs-table.tsx` | 使用日志每行的 `other` 只解析一次 |
| 新文件 `web/src/features/dashboard/lib/section-chunks.ts`，以及 `features/dashboard/index.tsx`、`features/dashboard/components/overview/overview-dashboard.tsx`、`components/layout/types.ts`（`NavLink.prefetch`）、`components/layout/components/nav-group.tsx`、`hooks/use-sidebar-data.ts` | 数据看板各分区的分块在悬停或聚焦侧栏「数据看板」和分区标签时预取，概览页打开 2 秒后空闲时也预取图表（省流量模式和 2G 网络不预取，没有权限的分区不预取） |
| 新文件 `web/scripts/precompress.mjs`（及 `.d.mts`）、`web/package.json`（`build` 改为 `rsbuild build && bun scripts/precompress.mjs`）、`web/vitest.config.ts`、`web/tsconfig.node.json`（测试和类型检查包含 `scripts/__tests__`） | 前端构建结束时给 `dist/static` 下大于 1 KB 的 JS、CSS、SVG、JSON 生成 brotli（质量 11）的 `<文件>.br`，后端对接受 brotli 的浏览器优先返回它（见第六节）。只用 `node:zlib`，Dockerfile 不变；构建多约 30 秒，`dist` 和二进制、镜像各大约 16 MB。上游改了 `build` 脚本时保留后半段 |
| 新文件 `common/session_secret.go`、`model/session_secret.go`（`server_secrets` 表、`InitSessionSecret`），以及 `common/init.go`（`InitEnv` 记下密钥是否来自 `SESSION_SECRET` / `CRYPTO_SECRET`）、`main.go`（`model.InitOptionMap()` 之后调用 `model.InitSessionSecret()`）、`model/main.go`（`AutoMigrate` 加 `ServerSecret`）、`model/option.go`（`KeepLoginAcrossRestartEnabled` 默认值与校验，`KeepLoginAcrossRestartSource` 只读）、`controller/option.go`（`GET /api/option` 返回 `KeepLoginAcrossRestartSource`）、`relay/common/safety_identifier.go`（「标识重启后会变」的提示改看 `common.CryptoSecretSurvivesRestart()`）、`controller/auth_guard.go`（审计「输入内容指纹」的密钥改用 `common.AuditFingerprintSecret()`）、`common/log_text.zh-CN.json`、`i18n/i18n_test.go`，测试 `model/session_secret_test.go`、`service/auth_session_test.go`、`controller/auth_session_test.go`、`controller/auth_guard_test.go`（`TestAuditFingerprintIsNotKeyedWithTheKeptLoginKey`） | 重启或更新后保持用户登录（见第二十二节），新增 `server_secrets` 表。上游调整 `InitResources` 的启动顺序时，`InitSessionSecret` 要留在第一个读 `common.SessionSecret` / `common.CryptoSecret` 的地方之前（现在是 `InitRedisClient` 和路由）；上游新增读这两个变量、或在 `init()` / 包变量里用它们算值的代码时，确认它不会在这之前运行。`server_secrets` 不能并进 `options` 表。`CryptoSecret` 可能就是数据库里保存的那把密钥：对用户输入的内容（可能是密码）算指纹再存进数据库或日志的代码要用 `common.AuditFingerprintSecret()` |
| 新文件 `web/src/features/system-settings/auth/keep-login-field.tsx`，以及 `auth/basic-auth-section.tsx`（把它放在第一项）、`auth/section-registry.tsx`、`auth/index.tsx`、`features/system-settings/types.ts`、`features/channels/components/channel-moderation-settings.tsx`（安全标识说明），测试 `auth/__tests__/keep-login-settings.test.tsx`、`auth/__tests__/registration-abuse-settings.test.tsx` | 「重启或更新后保持用户登录」开关、`SESSION_SECRET` 覆盖提示和「下次重启生效」提示（见第二十二节）。上游改基本身份验证设置页时保留这一项 |
| `model/user_session.go`（`RotateUserSessionRefresh`、`userSessionChangedAfterRotation`、`RevokeUserSessionByRefreshHash`、`AdvanceUserSessionAuthVersion`、`ShortSessionID`）、`service/auth_session.go`（`RefreshLoginSession`、`refuseUnmatchedRefreshToken`、`revokeForRefreshReuse`、`rotationsSinceRefreshToken`、`RevokeByRefreshToken`、`splitRefreshToken`、`WriteRefreshCookie`）、`service/auth_token.go`（`RefreshRotationInterval`、`maxRefreshTokenAncestry`）、`controller/auth_session.go`、`controller/user.go`（`WriteRefreshCookie`、`RevokeByRefreshToken` 的参数）、`common/log_text.zh-CN.json`（两行日志）、`docs/authentication.md`，测试 `model/user_session_test.go`、`service/auth_session_test.go`、`controller/auth_session_test.go`、`i18n/i18n_test.go` | 刷新登录时响应或 Cookie 丢失不再让用户退出，落后两次或更多的旧令牌才吊销会话，数据库出错不再清除登录 Cookie（见第二十二节末尾）。上游改刷新令牌的轮换、重用判断或 `user_sessions` 的 `previous_*` 列时，要保留五点：上一个令牌在后继被轮换之前一直有效，但会话里改了密码、2FA 或通行密钥就立即失效；90 秒内不重复轮换；只有「查不到会话」才算令牌无效，其他数据库错误返回 500；令牌里的会话编号只接受服务端签发时的写法（MySQL 比较时不分大小写，换个写法就能绕过重用判断）；轮换写库之后会话被安全变更推到新版本时，返回新版本的会话，不能当作已吊销 |
| `controller/task_plugin.go`（`GetTaskPluginOptions` 和 `relayRouteOptions` 里的 `models`），测试 `controller/task_plugin_test.go`（`TestGetTaskPluginOptionsReportChannelCapabilities`）；前端 `web/src/features/channels/api.ts`（`TaskPluginOption.models` 可缺失或为 null）、`features/channels/components/channel-plugin-extensions.tsx`、`components/dialogs/configure-models-dialog.tsx`、`components/drawers/{channel-provider-picker,channel-mutate-drawer}.tsx`，测试 `components/__tests__/{provider-selection,channel-configuration,plugin-channel-routes}.test.tsx` | provider 插件可以不写 `meta.models`：`/api/task_plugin_options` 对插件和不限模型的路由都返回 `"models": []`（上游返回 null），前端读插件选项的地方都按空列表处理。上游 rc.52 及以前，只要装了一个这样的插件，点「创建渠道」或任何渠道（包括普通的 OpenAI 渠道）的「更换提供商」，提供商列表都会读它的 `models.length` 报 TypeError，整个控制台变成「糟糕！出错了」，所有管理员都建不了渠道（编辑抽屉本身能打开，创建渠道的抽屉一打开就是提供商列表）。上游改这几处时保留接口里的空数组和前端的 `?? []`；上游自己修好后以上游为准。1.0 起换提供商时，模型列表如果正好就是上一个插件的列表，会被清空；渠道自己加的模型保留 |
| `web/src/i18n/static-keys.ts` 和 7 个语言包（「Non-text prompt」）；其余改动在定制版自己的 `relay/moderation/{moderation,extract}.go`、`relay/common/moderation.go`、`web/src/lib/content-moderation.ts`，测试 `relay/moderation/moderation_test.go`（`TestCheckTaskRejectsSoraPromptsThatAreNotText`、`TestCheckTaskAsksTheChannelWhenTheContextLacksItsSettings`）、`router/moderation_task_plugin_test.go`（`TestModeratedOpenAIChannelRejectsOtherTaskPlugins`） | 开启审查的 OpenAI 渠道上，`prompt` 不是字符串、或表单里另外上传了名为 `prompt` 的文件的 Sora 任务按「不支持审查」拒绝，没有或为空的 `prompt` 交给 Sora 插件自己拒绝；渠道本身开着审查、这次提交的上下文里却没有它的审查设置时，`CheckTask` 也按「不支持审查」拒绝（第十八节限制 7）。上游改 Sora 插件（`plugins/tasks/sora/plugin.js`）取提示词或转发上传文件的方式时，例如允许不带 `prompt` 提交，或从 `prompt` 以外的字段取文字，要同步改 `relay/moderation` 的 `taskPrompt`、`promptFileUploaded` 和限制 7。上游修好 remix（现在对已有任务返回 500）时，锁定原任务的渠道要经过 `middleware.SetupContextForSelectedChannel`，否则开着审查的渠道上的 remix 都会被拒绝；同时更新限制 7 里 remix 的说明，并确认 `router` 包里 remix 那个用例仍然通过 |
| `relaykit/dto/channel_settings.go`（`NovelAIFreeFallback` / `novelai_free_fallback`、`NovelAINoAnlasMessage` / `novelai_no_anlas_message` 及其校验，`NovelAIHDDisabled` 的说明）、`model/channel.go`（保存渠道时校验提示长度）、`i18n/keys.go` 和 `i18n/locales/{en,zh-CN,zh-TW}.yaml`（Anlas 用完的两条内置提示）、`common/log_text.zh-CN.json`（基础规格重发、直接按基础规格发送、Anlas 用完无法生成、账号读取失败的日志；NovelAI 客户端断开时「按 N 张图片计费」的 4 种警告改写实际计费张数，原来没有中文的 2 种补上中文），测试 `relaykit/dto/channel_settings_test.go`、`model/channel_settings_test.go`、`i18n/i18n_test.go`、`router/relay_router_test.go`；`controller/channel-billing.go`（`updateChannelNovelAIBalance` 的注释：余额查询同时解除基础规格重发的 KEY 标记）；前端 `web/src/features/channels/{types.ts,constants.ts,lib/channel-form.ts,lib/channel-configuration.ts,lib/channel-form-errors.ts,components/drawers/channel-mutate-drawer.tsx}`、测试 `components/__tests__/channel-configuration.test.tsx`、`web/src/i18n/static-keys.ts` 和 7 个语言包 | NovelAI 渠道「Anlas 用完时改用不花 Anlas 的出图」、「Anlas 用完时返回给用户的错误」和按需 HD（见第二十三节；其余在定制版自己的 `relay/channel/novelai/{free,adaptor,account,billing,generation,enhance,slots}.go` 和 `relay/novelai_handler.go` 里）。上游改渠道设置结构、渠道抽屉、i18n 键或使用日志内容渲染时保留这一项 |
| 新文件 `setting/billing_setting/novelai_pricing.go`（`novelai_pricing` 选项、默认价、校验、最低分组倍率、账单项目和日志说明）、`relay/common/provider_bill.go`（`RelayInfo.ProviderBill`：每次尝试的预扣和实际账单）、`service/provider_bill.go`（预扣 `ReserveNovelAIBill`、选渠道前的估算、结算替换模型价、`other.admin_info.provider_bill`），以及 `relay/common/relay_info.go`、`relay/request_billing.go`、`relay/compatible_handler.go`、`service/image_billing.go`、`service/text_quota.go`（按账单结算、分组倍率下限）、`controller/option.go`、`model/option.go`（选项读写和校验）、`controller/pricing.go`（模型广场按价格表显示 `nai-*`，返回 `novelai_pricing`）；`relay/helper/valid_request.go`（原生请求里参与计价的 `parameters` 字段类型校验）、`common/log_text.zh-CN.json`（账单超出预扣、预估无效、价格表加载失败三行日志）；测试 `service/text_quota_test.go`、`setting/billing_setting/tiered_billing_test.go`、`relay/convert_request_error_test.go`、`relay/helper/openai_image_request_test.go`、`controller/model_list_test.go`、`model/option_task_plugin_test.go`、`relay/channel/novelai/adaptor_test.go`、`router/relay_router_test.go`、`i18n/i18n_test.go`；前端新文件 `web/src/features/system-settings/billing/{novelai-pricing-section.tsx,novelai-pricing.ts}`，以及 `billing/{index.tsx,section-meta.ts,section-registry.tsx}`、`system-settings/types.ts`、`web/src/features/pricing/{index.tsx,types.ts,lib/price.ts,hooks/use-pricing-data.ts,components/model-details.tsx}`，`web/src/features/pricing/lib/model-helpers.ts`（`nai-*` 的分组价格按最低分组倍率抬高），`web/src/i18n/static-keys.ts` 和 7 个语言包（价格表、校验提示、使用日志项目），测试 `system-settings/__tests__/group-billing.test.tsx`、`pricing/__tests__/model-details-page.test.tsx` | NovelAI 价格表：NovelAI 渠道和 `nai-diffusion-*` 按实际操作计费，替换模型价（见第二十三节；分类和账号读取在定制版自己的 `relay/channel/novelai/{billing,account}.go` 里）。上游改 `PrepareImageBillingForRequest` / `PrepareChatImageBilling` / `PostTextConsumeQuota`、`RelayInfo`、选项加载或模型广场接口时保留这些钩子 |
| `common/log_text.zh-CN.json`（换 KEY、跳过 KEY 和没有 KEY 付得起的三行日志；排队已满、排队超时两行不再写「已返回 429」）、`i18n/i18n_test.go`；`controller/relay.go`（选定渠道后把 `service.RetryParam.AttemptsLeft()` 存进 `RelayInfo.RetryAttemptsLeft`，重试判断用它）、`service/channel_select.go`（`AttemptsLeft`：跨分组重试时后面的分组都没有这个模型的渠道就是 0）、`relay/common/relay_info.go`（`RetryAttemptsLeft`）；测试 `router/relay_router_test.go`（`TestNovelAIPriceTableBillsThroughTheRouter` 的跨分组子测试）；其余在定制版自己的 `relay/channel/novelai/` 里（新文件 `failover.go`，以及 `{adaptor,slots,free,enhance,billing,account}.go`，测试 `adaptor_test.go`） | NovelAI 渠道 Anlas 用完的 KEY 自动换下一个，Anlas 用完的 503 按重试设置换渠道，降级只在最后一次尝试（见第二十三节）。`relayTriesAnotherChannel` 和重试循环都用 `RelayInfo.RetryAttemptsLeft` 判断还会不会换渠道：上游改重试循环（`controller/relay.go`）、`CacheGetRandomSatisfiedChannel` 的跨分组计数或 `service.DecideRelayRetry` 时，保留选定渠道后设置 `RetryAttemptsLeft` 的那一行，并确认 `AttemptsLeft` 仍与下一次选渠道的结果一致；这个改动也让跨分组重试在最后一个分组用完后返回最后一次尝试的错误，不再是「分组 auto 下模型 … 的可用渠道不存在」 |
| `model/token.go`（`tokens.novelai_anlas` 列、`Update` 的字段列表）、`model/token_cache.go`（Redis 令牌缓存的 `NovelAIAnlas`，第 23 个参数）、`common/constants.go`（`TokenNovelAIAnlas*`、`ValidTokenNovelAIAnlas`）、`controller/token.go`（新建、编辑时校验并保存 `novelai_anlas`，编辑不传则保留）、`middleware/auth.go`、`constant/context_key.go`、`relay/common/relay_info.go`（`TokenNovelAIAnlas`）、`setting/billing_setting/novelai_pricing.go`（`free_only`、`FreeOnlyFor`）、`relay/{image_handler,compatible_handler,novelai_handler}.go`（`novelai.FreeOnlyChannelError`：非 NovelAI 渠道不接只用非 Anlas 额度的 `nai-diffusion-*`）、`relay/request_billing.go`（`novelai.FreeOnlyStreamsOneImage`：只用非 Anlas 额度的原生流式请求按 1 张预扣）、`i18n/keys.go` 和 `i18n/locales/{en,zh-CN,zh-TW}.yaml`（`novelai.free_only_*`、`novelai.wait_*`）、`common/log_text.zh-CN.json`；测试 `controller/token_test.go`、`controller/model_list_test.go`、`model/token_auto_groups_cache_test.go`、`setting/billing_setting/tiered_billing_test.go`、`i18n/i18n_test.go`、`router/relay_router_test.go`（`TestNovelAIPriceTableBillsThroughTheRouter` 的「the free allowance only」）；前端 `web/src/features/keys/{types.ts,lib/api-key-form.ts,components/api-keys-mutate-drawer.tsx}`、`web/src/features/system-settings/billing/{novelai-pricing.ts,novelai-pricing-section.tsx}` 及其测试、`web/src/i18n/static-keys.ts` 和 7 个语言包；其余在定制版自己的 `relay/channel/novelai/` 里（新文件 `free_only.go`，以及 `{adaptor,account,billing,failover,free,slots}.go`，测试 `adaptor_test.go`） | NovelAI「只用非 Anlas 额度」（全站默认 + 每个令牌的选择）和多 KEY 渠道先用不花 Anlas 的 KEY（见第二十三节）；`tokens` 表新增一列。上游改令牌表、令牌缓存的 Lua 脚本（`cacheInitToken` 的参数从第 23 个起是定制的）、令牌的新建和编辑接口、令牌抽屉或 `SetupContextForToken` 时保留 `novelai_anlas` 一路传到 `RelayInfo.TokenNovelAIAnlas`；上游给图片、聊天接口加新的转发入口时，在模型重定向之后同样调用 `novelai.FreeOnlyChannelError` |
| `relaykit/dto/channel_settings.go`（`MiniMaxVoiceMapping` / `minimax_voice_mapping` 和 `ValidateMiniMaxVoiceMapping`）、`model/channel.go`（保存渠道时校验）、`relay/channel/minimax/tts.go`（内置映射表 `defaultMiniMaxVoiceMapping`、`miniMaxVoiceID`）、`relay/channel/minimax/adaptor.go`（`ConvertAudioRequest` 用它填 `voice_setting.voice_id`），测试 `relay/channel/minimax/adaptor_test.go`（`TestConvertAudioRequestForSpeech`）、`relaykit/dto/channel_settings_test.go`、`model/channel_settings_test.go`；前端 `web/src/components/json-editor.tsx`（可选的 `templateLabel`，按钮文字可改；接收 `FormControl` 传来的 `id`、`aria-invalid`、`aria-describedby`，放到 JSON 文本框或表格输入框上，保存失败时抽屉才能聚焦到出错的映射）、`web/src/features/channels/{types.ts,constants.ts,lib/channel-form.ts,lib/channel-configuration.ts,lib/channel-form-errors.ts,components/drawers/channel-mutate-drawer.tsx}`，测试 `components/__tests__/channel-configuration.test.tsx`，7 个语言包 | MiniMax 语音合成的 OpenAI 音色映射（见第二十四节）。上游改 MiniMax 的 `ConvertAudioRequest` 时，音色要在合并 `metadata` 之前换好，让 `metadata.voice_setting.voice_id` 仍然优先；前端的 `MINIMAX_BUILTIN_VOICE_MAPPING`（`web/src/features/channels/constants.ts`）要和 Go 的内置表保持一致 |
| 新文件 `model/fingerprint.go`（23 张 `fp_*` 表及其读写函数）、`setting/operation_setting/fingerprint_setting.go`（`fingerprint_setting.*` 设置项与取值范围校验）、`service/fingerprint/`（直连执行器、密钥封装、规范化 JSON、默克尔树、参数档、题库批次、方法版本、基准登记与校准）及其子包 `service/fingerprint/{stats,probe,judge}`、`controller/fingerprint.go`（管理接口和 `fingerprint_register` 系统任务），测试 `service/fingerprint/fingerprint_test.go`；以及 `model/main.go`（`AutoMigrate` 加 26 张 `fp_*` 表）、`model/option.go`（`validateOptionValue` 里 `fingerprint_setting.` 前缀的一个 `if`）、`model/system_task.go`（`SystemTaskTypeFingerprintRegister`）、`service/protected_fetch_client.go`（`NewStrictProtectedFetchHTTPClient`，`ssrfProtectedRoundTripper` 加 `validateURL`、`strict` 两个字段）及其测试 `service/protected_fetch_client_test.go`、`controller/system_task_handlers.go`（`RegisterScheduledSystemTasks` 注册 `fingerprintRegisterHandler` 并调用 `fingerprint.Configure`）、`router/api-router.go`（`/api/fingerprints/admin` 路由组）、`middleware/access_token_routes.go`（这组路由的 `ops:read` / `ops:write` 规则）、`deploy/docker-compose.yml` 和 `deploy/.env.example`（透传 `FINGERPRINT_DATA_KEY`）、`go.mod`（新增直接依赖 `golang.org/x/mod v0.35.0`，供 `service/fingerprint/merkle.go` 的 tlog 使用；它原本只作为传递依赖出现在 `go.sum` 里，`go.sum` 不变）、`web/src/i18n/static-keys.ts` 和 7 个语言包（76 条后端消息）；**第 2 阶段**新增：新文件 `model/fingerprint_log.go`（`fp_log_state` 表，透明日志条目、哈希、检查点和锚定的读写）、`service/fingerprint/` 下的 `wire.go`、`executor_e2e.go`、`client_profiles.go`、`audit_account.go`（端到端执行器与审计账号）、`audit_*.go`（运行器：日计划与每 N 天审计的周期（`audit_interval.go`）、启动与审计账号余额检查、调度、定稿、状态机、复核队列与复核前的漂移复检、预算、渠道诊断、漂移、维护）、`notices.go`（root 通知：只发给 root，每种通知一个通知类型 `fingerprint_<种类>`，按「种类+对象」在 `fp_admin_notices` 去重，发送成功后才记已发）、`tlog.go` 与 `log_*.go`（透明日志、条目、创世、密钥与 `fingerprint keygen`、检查点、读取）、`anchor_*.go`（Rekor、OpenTimestamps、比特币区块头、锚定任务）、`batch_lifecycle.go`（题库批次的承诺、启用、退役、揭示）、`eval_bundle.go` 与 `eval_harness.go`（评估证据包导出与导入、实验实例的评估场景）、`passive.go` 与 `passive_*.go`（被动统计、分帧、检测器与告警）、`overview.go`（管理概览）、`registration_derive.go` 与 `registration_lineup.go`（派生空答案记为无效的基准、LINEUP 会话池）、`fillers.go`、`registration_filler.go` 与 `probe/filler.go`（填充请求：语料的取用、生成与抽检），以及新文件 `model/fingerprint_filler.go`（填充语料 2 张表）、`controller/fingerprint_filler.go`（填充语料的 6 个管理接口），以及 `service/relay_usage_observer.go`、`relay/common/usage_observation.go`、`controller/fingerprint_log.go`、`controller/fingerprint_channel_probe.go`、`middleware/fingerprint_log.go`、`cmd/fpverify/`（含 `testdata/` 和本阶段唯一的新测试文件 `cmd/fpverify/fpverify_test.go`）；定制文件 `model/fingerprint.go`（7 张新表和已有表的 68 个新列、6 个新索引，只增不改）、`setting/operation_setting/fingerprint_setting.go`（35 个新设置、8 个保留名）、`service/fingerprint/` 里第 1 阶段的文件（`deps.go`、`method.go`、`calibration.go`、`registration*.go` 等：方法记录加审计、被动统计和两道防误判关口的参数，基准的校准要通过验收才启用，空答案记为无效，登记不再自动激活方法版本）、`controller/fingerprint.go`（审计目标、运行、事件、预算、审计账号、被动统计等管理接口和第 2 阶段的系统任务处理函数）；上游文件 `model/system_task.go`（再加 10 个任务类型常量）、`main.go`（`fingerprint keygen` 子命令分发，紧挨 `plugin`）、`controller/system_task_handlers.go`（注册第 2 阶段的任务、`fingerprint.Configure` 的完整 `Deps`、启动时检查 `FINGERPRINT_E2E_LAB_ORIGIN`、在每个节点启动被动统计并注册为中转用量的观察者）、`controller/channel-test.go`（`testChannel`（1.0 起是 `runChannelTest`）拆出 `newChannelTestContext` / `exchangeWithChannel` / `recordChannelTestLog`，纯代码移动）、`controller/audit.go`（4 个审计动作模板）、**`service/text_quota.go`（计费受控文件，只加一行只读的观察者调用）**、`service/user_notify.go`（`NotifyRootUsers`，返回实际发出的条数）、`service/protected_fetch_client.go`（`NewOriginLockedFetchHTTPClient`）、`common/ssrf_protection.go`（`ErrFetchTargetRefused`）、`constant/context_key.go`、`relay/channel/api_request.go`（记下上游请求 ID 的类别）、`relay/common/relay_info.go`（`InitChannelMeta` 每次尝试先清空这个类别）、`tokenkit/tokenizer.go`（`CountExact`，独立模块，要在 `tokenkit/` 里 `GOWORK=off go build ./...`）、`router/api-router.go`、`middleware/access_token_routes.go`（61 条新规则，其中 7 条只认浏览器登录会话）、`common/log_text.zh-CN.json`、`i18n/keys.go` 与 `i18n/locales/*.yaml`（38 种 root 通知）、`web/src/features/usage-logs/lib/format.ts`（4 个指纹操作审计模板）、`web/src/features/usage-logs/audit/lib/audit-details.ts`（操作审计详情的参数名：指纹操作的审计账号 ID、公钥 ID，以及所有操作通用的 `user_id`）、`web/src/i18n/static-keys.ts` 和 7 个语言包、`deploy/docker-compose.yml`、`deploy/.env.example`（透传三个密钥文件变量）、`.gitignore`（忽略 `keygen` 的输出目录 `deploy/fingerprint-keys/`）；测试 `controller/channel_test_internal_test.go`、`controller/system_task_test.go`、`controller/responses_websocket_test.go`、`service/text_quota_test.go`、`service/task_billing_test.go`、`service/user_notify_test.go`、`service/protected_fetch_client_test.go`、`router/relay_router_test.go`、`router/access_token_scope_test.go`、`relay/common/relay_info_test.go`、`relay/channel/api_request_test.go`、`relay/responses_websocket_test.go`、`tokenkit/tokenkit_test.go`、`service/fingerprint/fingerprint_test.go`、`web/src/features/usage-logs/audit/__tests__/details.test.tsx`（第 2 阶段的管理功能只有接口，没有控制台页面；前端只加了消息文案和操作审计的显示）；**按站点模型名审计**新增：新文件 `service/fingerprint/public_status.go`（用户可读的模型状态摘要，每节点缓存 60 秒）、`service/fingerprint/target_suggest.go`（站点模型名的基准建议，含一份与 `relay/helper/model_mapped.go` 一致的模型映射遍历，测试固定两者一致）、`controller/fingerprint_public.go`（`GET /api/fingerprints/models`）；定制文件 `model/fingerprint.go`（`fp_audit_targets` 新增 `baseline_model_key`、`relay` 两列，`relay` 可为空；运行列表按模型过滤、两条渠道运行查询）、`service/fingerprint/audit_*.go`、`fillers.go`、`overview.go`（共用基准的读取、每日 BH 校正按 `relay` 分两组、Gemini 路径的跳过和概览警告）、`registration*.go`（预估返回 FC 批次数）、`params.go`（Google 推理默认 `low`）、`setting/operation_setting/fingerprint_setting.go`（`public_status_enabled`）、`controller/fingerprint.go`、`middleware/fingerprint_log.go`（`FingerprintPublicStatus`）；上游文件 `controller/misc.go`（`/api/status` 加 `fingerprint_public_status_enabled`）、`router/api-router.go` 和 `middleware/access_token_routes.go`（2 条新规则）、`web/src/hooks/use-sidebar-data.ts`（侧边栏「模型状态」入口）、`web/src/features/auth/types.ts`、`web/src/routeTree.gen.ts`（新路由）；测试 `model/migration_dialector_test.go`、`controller/system_task_test.go`、`router/access_token_scope_test.go`、`service/fingerprint/fingerprint_test.go`；**简化设置**（厂商密钥、多选添加站点模型名、一键准备基准、首次设置和免密钥快速检测）新增：新文件 `model/fingerprint_easy.go`（`fp_vendor_keys`、`fp_quick_checks`、`fp_registration_queue` 3 张表和控制台的批量读取）、`service/fingerprint/` 下的 `vendor_keys.go`、`console_reads.go`（控制台快照和每节点缓存）、`site_models.go`、`catalog.go`（OpenRouter 公开模型目录）、`quick_setup.go`、`setup_status.go`、`quick_check.go`，子包 `service/fingerprint/quickcheck/`（从 LLMprobe-engine 移植并修改的身份信号检测，AGPL-3.0-only，含 `LICENSE.llmprobe-engine` 和本次唯一的新测试文件 `quickcheck_test.go`）、`controller/fingerprint_easy.go`（新接口）；定制文件 `model/fingerprint.go`（`fp_audit_targets` 新增可为空的 `pending_enable`、`quick_check` 两列；删除参考源和审计目标时说明被哪个基准或运行挡住）、`setting/operation_setting/fingerprint_setting.go`（7 个 `quick_check_*` 设置）、`service/fingerprint/` 里已有的 `deps.go`、`audit_engine.go`、`audit_budget.go`（预算池 `quick`）、`overview.go`、`public_status.go`、`target_suggest.go`、`types.go`、`wire.go`、`executor_e2e.go`、`executor_direct.go`、`controller/fingerprint.go`、`controller/system_task_handlers.go`（`Deps` 加 `UsableGroups`、`SitePrice`、`ChannelCandidatesMany`）、`controller/audit.go`（2 个审计动作模板）；上游文件 `model/main.go`（`AutoMigrate` 加 3 张表）、`model/system_task.go`（`SystemTaskTypeFingerprintQuickCheck`）、`model/channel_cache.go`（`CacheGetGroupModelChannelIDs`）、`router/api-router.go` 和 `middleware/access_token_routes.go`（20 条新规则：8 条 `ops:read`、12 条 `ops:write`）、`common/log_text.zh-CN.json`、`NOTICE`、`THIRD-PARTY-LICENSES.md`；测试 `model/migration_dialector_test.go`、`controller/system_task_test.go`、`router/access_token_scope_test.go`、`service/fingerprint/fingerprint_test.go` | 模型真伪审计（第 1、2 阶段，总开关 `fingerprint_setting.enabled` 默认关，运维步骤见第二十五节）：统计库、探针与题库、判定引擎、方法版本记录，以及管理员手动发起的基准登记。root 接口 `/api/fingerprints/admin/*` 管理参考源（直连 Key 或借用同类型渠道）、先出预估再按预估哈希确认、以系统任务 `fingerprint_register` 在主节点执行（同一时间只跑一个，失败或中断后可续跑），并查看运行、基准、题库批次元数据、评测结果和方法版本。**数据密钥**：参考源 Key、未揭示的题库和登记的工作状态用 `FINGERPRINT_DATA_KEY`（`openssl rand -hex 32` 生成；没设时由环境变量里的 `CRYPTO_SECRET` 派生，两者都没有时不能保存参考源 Key，也不能发起登记）加密保存，任何接口都不返回。保存第一个参考源之前定下来，之后不能再改：改动它、改动用来派生的 `CRYPTO_SECRET`、或原来靠 `CRYPTO_SECRET` 派生后来再设置 `FINGERPRINT_DATA_KEY`，都会让已保存的 Key、题库和未完成的登记无法解密。只执行 `docker compose pull` 更新的服务器上，compose 文件要手动加上 `- FINGERPRINT_DATA_KEY=${FINGERPRINT_DATA_KEY:-}` 这一行，否则 `.env` 里的值传不进容器（和第二十二节 `SESSION_SECRET` 那一行一样）。**方法**（写进方法版本；改了设置要在「方法版本」里激活新版本才生效，已有版本不变）：FC 题的类别和检验列由另外 `fc_derivation_samples`（默认 100）次目标回答决定，这些回答不计入参考计数；每题按固定的列布局（最常见答案、常见答案、其余已知答案、其他）折叠成 2×K 表做置换检验（4999 次，随机流的推导写在方法记录里，可复算）；参考和审计的回答全落在同一列的题记为 `single_column`（p 值为 1），计入最少题数但不参与合并；其余各题的 p 值分别用 Fisher 方法和截断的 Cauchy 方法（输入截在 0.99）合并，取两者中较小的乘以 2（Bonferroni 校正，最大为 1）作为 FC 层的 p 值：Fisher 方法抓分散在很多题上的小差异，Cauchy 方法抓少数几题上的大差异（每个回答都是单独的新请求，各题相互独立）；合并各层 p 值的 Cauchy 方法同样把输入截在 0.99；替换比例按逐答案的不一致率估计，区间按题目分块自助法，并假设审计请求不会粘在同一个后端上（校准另报 `mix_sticky` 场景，看这一假设不成立时区间覆盖率掉多少）。校准的每次模拟审计从登记存下的 FC 答案里不放回地抽每题 10 个回答（和真实审计一样都是新回答），只有某题存下的有效答案不足 10 个时才放回抽，报告里按场景记下这样的题数。`kbf_batch_size` 至少 30、`fc_questions_per_batch` 至少 8（判定需要的最少有效答案和题数），更小的方法版本不能激活。**登记**：预估比以前多一步 `fc_derivation`（每批 16 题约多 1,600 次目标请求）。每个请求发出前，先把可能花费的上限写进运行记录的 `cost_estimate`（运行中看到的是这个上限，结束或失败后是实际花费），所以进程被杀后续跑也不会超出确认的预算；参考源填写的单价是计费下限，OpenRouter 自带 Key（BYOK）的请求另加上游实际费用，已发出但没收到回答（断线、超时、取消）的请求按最坏情况计费。同一模型再次登记时跳过它以前所有 KBF 题库（含已揭示的）里的题；诚实模拟审计一次也通不过（例如 KBF 和 FC 两层没有同时有效）的登记只生成 `partial` 基准，不顶替正在用的基准。参考源被待运行或运行中的登记用作目标或判别源时不能删除；修改这样的参考源会让那次登记续跑时提示「预估已变化」。参考源只通过强制 SSRF 防护客户端访问（只允许 https、443 端口、公网 IP，不走环境变量代理）。上游改 `RegisterScheduledSystemTasks`、`validateOptionValue` 或受保护抓取客户端时保留这些钩子；`AutoMigrate` 里的 `fp_*` 表不能去掉。**第 2 阶段**：端到端审计（审计账号是普通用户和普通令牌，经 `e2e_base_url` 的公网域名走完整中转流程；`fp_audit_accounts` 是唯一标记，中转代码从不读它；端到端路径上 L1 只记标记、LINEUP 只作参考、L0 型号不符只记标记，等诚实场景的评估零误判后才由新的方法版本改为硬证据）、复核审计（引起复核的 REJECT 所用的基准 24 小时内没核对过时，先做一次漂移复查，最多等 8 小时）、渠道诊断（借 `testChannel` 的共享函数，消费日志 `Other.fingerprint_probe=true`，不扣费，但计入 `quota_data` 排行）、每周漂移复查（不通过就把基准标为 `stale` 并通知 root，公开状态为「证据不足：基准待更新」；重新登记必须由管理员确认预估费用，系统从不自动花钱）、被动统计（`PostTextConsumeQuota` 里只读、非阻塞、按 `passive_sample_rate` 抽样，结算结果逐字段不变）、透明日志与每小时签名检查点、每天锚定到 Sigstore Rekor（生产；实验实例用 Rekor staging）和至少 3 个 OpenTimestamps 日历、题库批次的承诺/启用/退役/揭示、评估证据包导出与导入、基准启用前的校准验收（诚实误报率及其 95% 置信上界不超过 1.5 × `alpha_audit`，诚实 INCONCLUSIVE 不超过 20%），以及开源校验工具 `cmd/fpverify`（只依赖标准库和 `golang.org/x/mod`）。**通知**：只发给 root；同一对象 24 小时内只发一次（基准过期 7 天一次），发送成功后才记录，root 要配置能送达的通知方式（见第二十五节）。**密钥**：`FINGERPRINT_LOG_SIGNING_KEY[_FILE]`、`FINGERPRINT_ANCHOR_KEY[_FILE]`（轮换时另加 `FINGERPRINT_LOG_PREVIOUS_SIGNING_KEY[_FILE]`），只从环境变量或文件读取，不进数据库、不进任何接口；compose 只透传 `_FILE` 变量，密钥文件放在 `./data` 以外并只读挂载；所有主节点要用同一套。透明日志的 origin 由签名密钥的名字固定，初始化之后不能改。**公开日志** `/api/fingerprints/log/*` 只有在 `enabled` 和 `public_log_enabled` 都打开时才对匿名访问开放，否则只有 root 和持有「模型审计：查看」的管理员（个人访问令牌需 `model_audit:read`，以前是 `ops:read`）；`public_log_enabled` 在第 3 阶段之前保持关闭。**只认浏览器会话的接口**：`POST /log/init`、`POST /log/keys`、`POST /evals/import`、`GET`/`POST /batches/:batch_id/review`、`GET`/`POST /fillers/:corpus_id/review`，个人访问令牌一律拒绝，要在 root 登录的浏览器标签页的开发者工具里调用（步骤见第二十五节）。**预算**：按日、按预算池（`e2e`、`reference`、`registration`）记录 token 和估算美元，每次请求一行（`fp_run_requests`）；预算紧张时先停渠道诊断，再降低端到端审计频率，复核审计永远放行（超额时通知 root）；上限按美元（`budget_unit`，默认 `usd`），token 上限可作第二道上限；预算日按 UTC，已定。**数据库**：自定义 `SQLITE_PATH` 时保留 `_txlock=immediate` 和 `busy_timeout`，否则透明日志并发追加只会报错重试、变慢；MySQL 上只差大小写、重音或尾随空格的模型键见第二十五节。**日志**：不要设置 `DEBUG=true`，调试输出可能含请求内容和上游错误原文（其中有未揭示的探针文本）。`FINGERPRINT_E2E_LAB_ORIGIN` 只用于实验环境，生产不要设置。合并上游时：保留 `PostTextConsumeQuota` 里的观察者那一行、`relay/channel/api_request.go` 记请求 ID 类别的三行和 `InitChannelMeta` 里清空它的那几行、`testChannel` 拆分出的三个函数、`AutoMigrate` 里全部 26 张 `fp_*` 表、`RegisterScheduledSystemTasks` 的注册、`Configure` 和被动统计观察者的注册（`RegisterRelayUsageObserver`）、`validateOptionValue` 里的 `fingerprint_setting.` 钩子、`NotifyRootUsers` 的返回值、`main.go` 里的 `fingerprint` 子命令分发；**简化设置**（运维步骤见第二十五节「简化设置」）：厂商密钥用数据密钥加密保存、只在请求头里发送、任何接口都不返回；快速检测不需要参考源 Key，是默认的检测，结果按「快速检测」显示在用户页（第一次发现问题只显示待复核，至少隔 20 小时、换一天重复才算不一致），不进透明日志。合并上游时另外保留 `model/channel_cache.go` 的 `CacheGetGroupModelChannelIDs`、`AutoMigrate` 里新增的 3 张表、`NOTICE` 里「Ported source code」一节；**快速检测作为默认**（运维步骤见第二十五节）新增：新文件 `service/fingerprint/quick_state.go`（快速检测的公开状态、判定对象规则、每日轮换计划）；定制文件 `model/fingerprint_easy.go`（`fp_quick_checks` 新增 `reading`、`accuse_key` 两列，旧行 `quick_check` 为空时启动时改为开；公开读数、按名字的最新读数、分组耗时与积压等批量查询；`FpNameVendor` 借用模型广场按名称识别供应商的规则，区分没写明型号的别名和引擎没有数据表的厂商的型号）、`model/fingerprint.go`（`HasFpAuditTargets`、`HasFpDeepAuditTargets`、公开页用的 e2e 状态、按 key 批量统计被动告警和渠道抽查）、`setting/operation_setting/fingerprint_setting.go`（`quick_check_enabled` 默认开、新增 `quick_check_fresh_days`、去掉 `quick_check_public`）、`service/fingerprint/{public_status,quick_check,console_reads,overview,setup_status,notices,site_models}.go`、`quickcheck/verdict.go` 与 `quickcheck/gemini.go`（`Supported`/`Exact`/`Identity`）、`controller/fingerprint*.go`（新建默认值、批量添加的 `deep`、批量修改接口、计费表达式的估价）、`web/src/features/model-status/*`、`web/src/features/model-audit/*`；上游文件 `model/main.go`（AutoMigrate 之后调用 `BackfillFpAuditTargetQuickCheckTx`）、`router/api-router.go` 和 `middleware/access_token_routes.go`（`POST /api/fingerprints/admin/audit-targets/bulk-update`，`ops:write`）、`i18n/keys.go` 与 `i18n/locales/*.yaml`（3 种 root 通知 `quick_finding`、`quick_confirmed`、`quick_daily_started`）、`common/log_text.zh-CN.json`、`web/src/i18n/static-keys.ts` 和 7 个语言包（含 vi 三处译文修正）、`web/src/components/data-table/toolbar/bulk-actions.tsx`（`DataTableBulkActions` 新增可选的 `className`，合并到工具栏容器上；模型审计用它把浮动的批量操作栏抬到页脚分页之上，不传时和原来一样）；测试 `model/migration_dialector_test.go`、`controller/system_task_test.go`、`router/access_token_scope_test.go`、`service/fingerprint/fingerprint_test.go`、`service/fingerprint/quickcheck/quickcheck_test.go`。`fingerprintSitePrice` 只读调用 `pkg/billingexpr`（估算检测费用，不改计费）。合并上游时保留 `migrateDB` 里那一行回填调用 |
| 新文件 `controller/auth_guard.go`、`middleware/auth-guard.go`、`web/src/features/auth/lib/auth-guard.ts`、`web/src/features/auth/hooks/use-wait-deadline.ts`、`web/src/features/usage-logs/lib/auth-audit.ts`，以及 `common/constants.go`（找回密码与登录防护的开关和数字）、`model/option.go`（这些选项的注册与解析）、`setting/operation_setting/register_protection_setting.go`（选项名、取值范围、校验）、`controller/misc.go`（`SendPasswordResetEmail` 的验证码、每邮箱限额与审计，`/api/status` 的 `password_reset_captcha`、`login_captcha`、`password_reset_email_cooldown`）、`controller/user.go`（`Login` 的登录验证码、登录锁定与失败审计，用户管理的「解除登录锁定」）、`controller/login_verification.go`、`controller/access_token.go`、`controller/audit.go`（重置与登录审计的内容模板）、`model/user.go`（`FindPasswordLoginUser`、只认完全相同邮箱的 `GetUniqueUserByEmail`）、`model/audit_log.go`（审计按邮箱筛选）、`model/log.go`、`model/errors.go`、`middleware/register-captcha.go`、`middleware/register-rate-limit.go`、`service/captcha.go`（验证码图片限流）、`service/login_verification.go`、`service/security_verification.go`、`common/log_text.zh-CN.json`；前端 `features/auth/api.ts`、`features/auth/components/register-captcha-field.tsx`、`features/auth/hooks/use-register-captcha.ts`、`features/auth/forgot-password/components/forgot-password-form.tsx`、`features/auth/sign-in/components/user-auth-form.tsx`、`features/auth/secure-verification/{hooks/use-secure-verification.ts,types.ts}`、`features/auth/types.ts`、`features/system-settings/auth/{bot-protection-section,index,section-registry}.tsx`、`features/system-settings/{types.ts,hooks/use-update-option.ts}`、`features/usage-logs/audit/{api.ts,components/audit-log-filter-bar.tsx,components/audit-log-viewer.tsx,lib/audit-details.ts}`、`features/usage-logs/lib/format.ts`、`features/users/{components/data-table-row-actions.tsx,lib/user-actions.ts,types.ts}`、7 个语言包与 `static-keys.ts`；测试 `controller/auth_guard_test.go`（新文件）、`controller/{security_enrollment,user_manage,user_register}_test.go`、`middleware/rate_limit_test.go`、`model/{option_auto_group,user_update}_test.go`、`router/plugin_router_test.go`，前端新测试 `features/auth/forgot-password/__tests__/forgot-password-form.test.tsx`、`features/auth/hooks/__tests__/use-wait-deadline.test.ts`、`features/auth/sign-in/__tests__/password-login-guard.test.tsx`，以及 `features/auth/api.test.ts`、`features/auth/otp/__tests__/login-verification.test.tsx`、`features/system-settings/auth/__tests__/bot-protection-settings.test.tsx`、`features/usage-logs/audit/__tests__/{details,viewer}.test.tsx`、`features/users/components/__tests__/step-up-verification.test.tsx` | 找回密码与登录防护：6 位字母数字图形验证码（`service/captcha.go`）、每邮箱重置邮件限额、登录失败锁定、重置与登录失败写审计（见第十九节）。这一行是后来补的（df1bb3a3 合入时漏写）。上游再改找回密码或登录时保留：先占发信名额（`takeAccountEmailSlot`）再计每邮箱限额、每个请求写一条审计（1.0 起查账号和发信在回答以后才做，后台任务里不能用 `gin.Context`，请求信息先存进 `auditOrigin`）、未注册的邮箱得到同样的回答、验证码和限额的检查顺序；`controller/auth_guard_test.go` 会检查 |
| 新文件 `model/password_reset_token.go`、`controller/password_reset_link.go`，以及 `model/main.go`（AutoMigrate 加 `PasswordResetToken`）、`controller/misc.go`（`SendPasswordResetEmail` 和 `ResetPassword` 各一处改为调用新文件，`/api/status` 的 `password_reset_link_valid_minutes`）、`controller/auth_guard.go`（重置审计的参数与归属、冷却和上限提示文案）、`common/email.go`（SMTP 邮件头加 `MIME-Version`）、`router/web-router.go`（`/user/reset`、`/reset` 页面加 `Referrer-Policy: no-referrer`，并用不含统计脚本的首页 `PrivateIndexPage`）、`main.go`（生成 `PrivateIndexPage`）、`common/constants.go`、`model/option.go`、`setting/operation_setting/register_protection_setting.go`（`PasswordResetLinkValidMinutes`）、`i18n/keys.go` 与三个 yaml（`email.password_reset.single_use`、`email.password_reset.next_step`）、`common/log_text.zh-CN.json`；前端 `routes/(auth)/user/reset.tsx`、`routes/(auth)/reset.tsx`、`features/auth/reset-password-confirm/*`、`features/auth/auth-layout.tsx`（`reloadDocument`：左上角站点名整页打开首页）、`features/auth/api.ts`、`features/auth/types.ts`、`components/copy-button.tsx`（`onCopyResult`）、`features/auth/forgot-password/components/forgot-password-form.tsx`、`features/system-settings/auth/{bot-protection-section,index,section-registry}.tsx`、`features/system-settings/{types.ts,hooks/use-update-option.ts}`、`features/system-settings/general/system-info-section.tsx`、`features/usage-logs/lib/auth-audit.ts`、`features/usage-logs/audit/lib/audit-details.ts`、7 个语言包与 `static-keys.ts`；测试 `controller/auth_guard_test.go`、`controller/email_delivery_test.go`（上游测试，改为新链接格式）、`controller/user_manage_test.go`（夹具返回数据库位置）、`model/option_auto_group_test.go`、`router/web_router_test.go` 及前端 `__tests__` | 重置密码链接存数据库（只存 SHA-256），重启、多节点、再次申请后旧链接仍可用，只能用一次，成功重置或改密码后全部失效，有效期可设（默认 30 分钟），失败原因分为过期 / 已使用 / 已失效 / 未知 / 不符 / 格式错误 / 服务器出错（见第十九节），重置成功后发安全通知邮件。上游再改找回密码时保留：链接不带邮箱、`ResetPassword` 按令牌哈希查找、先核对令牌再计算密码哈希、兑换与改密码在同一事务、重置审计行的 `email` 参数用令牌行里的地址（审计按邮箱筛选依赖它）、`ResetUserPasswordByEmailUser` 不再被重置链接调用、用户删除事务里不要删除 `password_reset_tokens`（锁顺序）、上游改 `InjectUmamiAnalytics` / `InjectGoogleAnalytics` 的占位注释或新增统计脚本时同步 `main.go` 里 `privateIndexPage` 的替换（重置页面不能加载统计脚本）；`controller/auth_guard_test.go` 的 `TestPasswordResetLinkLifecycle` 会检查 |
| 新文件 `controller/login_email.go`、`service/login_email.go`、`controller/login_email_test.go`，以及 `controller/user.go`（`setupLogin` 里 `StartLoginVerification` 之后的一处、`Register` 里的 `trustLoginBrowser`、「解除登录锁定」清发送计数）、`controller/option.go`（`EmailDomainWhitelist` 统一写法；保存前调用 `checkLoginEmailSettings`：打开开关、开关开着时改邮件设置或邮箱规则，先检查再保存，不能先存再恢复）、`controller/{password_reset_link,audit}.go`、`service/{login_verification,security_verification}.go`（`VerificationMethodOption` 的 `email`、`email_required`、`email_change_required`、`email_change_reason`、`email_rules`）、`service/email_binding.go`（`AccountEmailPolicy`：邮箱规则，可以带上还没保存的设置来判断；`RefusedAccountEmail`、`CurrentAccountEmailRules`：已有账号的邮箱按现在的规则还能不能用）、`model/login_verification.go`（`CreateUserSessionFromLoginFlow` 多一个地址参数、`ConfirmLoginEmailWithTx`）、`model/auth_flow.go`（`consumeAuthFlow`、`login_email_trust`、`mail_test`）、`middleware/auth-guard.go`（验证码发送上限）、`middleware/rate-limit.go`（`LoginEmailRateLimit`）、`common/{constants,email,email_ntlm_auth,email_resend}.go`（`MailSettings`：可以用还没保存的设置发信，上游 1.0 的 `smtpSettings` 做的是同一件事，不要合并进来；`MailUnconfirmedError`：邮件交出去了但没等到确认）、新文件 `common/email_domains.go`、`model/option.go`（`GetStoredOptionValues`、`ValidateOptions`）、`setting/operation_setting/register_protection_setting.go`、`router/api-router.go`（`POST /api/user/login/email/send`、`/login/email/verify`）、`i18n/`、`common/log_text.zh-CN.json`；前端 `features/auth/otp/`、`features/auth/{constants.ts,hooks/use-auth-redirect.ts,lib/auth-guard.ts,secure-verification/{api,types}.ts}`、`features/system-settings/{auth/bot-protection-section.tsx,integrations/email-settings-section.tsx,hooks/use-mail-tested-update.tsx,components/mail-test-dialog.tsx}`、`features/usage-logs/{audit/lib/audit-details.ts,lib/{auth-audit,format}.ts}` | 登录邮箱验证码（见第十九节）。上游再改登录或第二步验证时保留：开关关着时回答不变；换掉不合规则的邮箱必须先验证旧邮箱（`requireAnotherAddress` 是唯一入口）；所有第一步（密码、第三方）都经过 `setupLogin`，不能有绕过它直接发会话的新入口；有两步验证或 Passkey 的账号不发邮件 |
| 新文件 `model/channel_novelai_account.go`（`other_info.novelai_account` 的读写、`NovelAIV5State` 状态判断与阈值、写入时按库里的 KEY 核对、`RemapNovelAIAccountKeys`、汇总与详情视图、`KeepNovelAIAccount`）、`service/novelai_account.go`（唯一写入入口 `RecordNovelAIReadings` 和 root 通知）、`controller/channel_novelai_account.go`（单 / 多 KEY 读取与限速、`novelai_v5` 筛选和排序、`GET /api/channel/novelai_usage`、`GET /api/channel/:id/novelai_account`）；`controller/channel-billing.go`（`updateChannelBalance` 对 NovelAI 改走新函数并记录完整读取，原 `updateChannelNovelAIBalance` 删除；`UpdateChannelBalance` 在「多 KEY 内置渠道不支持余额查询」之前放行 NovelAI；`updateAllChannelsBalance` 把 `ctx` 传给 `updateBalanceInRun`）、`controller/channel_balance.go`（`updateBalanceInRun` 多了 `ctx` 参数，NovelAI 渠道在最前面分流）、`controller/channel-test.go`（测试 NovelAI 渠道时记录读到的账号或失败原因）、`controller/channel.go`（`channelForReader`（以前叫 `clearChannelInfo`）调 `ShowNovelAIAccount`，只能调一次：附 `novelai_account` 汇总并从 `other_info` 去掉原始记录；`GetAllChannels` / `SearchChannels` 开头的 `novelai_v5` 分流；`UpdateChannel` 提交 `other_info` 时用 `KeepNovelAIAccount` 保留库里的读取；改 KEY、`delete_key`、`delete_disabled_keys` 的 `UpdateChannelLocked` 回调里调 `RemapNovelAIAccountKeys`，之后 `RecordNovelAIReadings(id, nil)` 重算余额）、`controller/channel_authz.go`（`novelai_account` 只读字段）、`model/channel.go`（`Channel.NovelAIAccount`；`ClearBalance` 一并删 `novelai_account`；`GetOtherInfo` 遇到 `other_info` 为 `null` 时返回空 map，调用方可以直接写入）、`router/channel-router.go`（两条 `channel:read` 路由）、`i18n/keys.go` 和 `i18n/locales/{en,zh-CN,zh-TW}.yaml`（root 通知 5 条）、`common/log_text.zh-CN.json`（2 行）；前端 `web/src/components/data-table/layout/data-table-page.tsx`（`beforeTable` 插槽）、`web/src/features/channels/{types.ts,api.ts,constants.ts,lib/channel-actions.ts,components/channels-columns.tsx,components/channels-table.tsx,components/dialogs/balance-query-dialog.tsx}`、`web/src/features/channels/components/{channels-provider.tsx,channels-primary-buttons.tsx,channel-priority-controls.tsx}`（V5 筛选下的「V5 紧急程度」排序：`v5SortChosen` 状态、排序下拉框多一项）、`web/src/routes/_authenticated/channels/index.tsx`（`v5` 查询参数）、`web/src/i18n/static-keys.ts` 和 7 个语言包，新文件 `web/src/features/channels/{lib/novelai-account.ts,components/novelai-account-summary.tsx,components/novelai-usage-banner.tsx,components/dialogs/novelai-account-dialog.tsx}`；测试 `controller/channel_billing_test.go`、`controller/channel_test_internal_test.go`、`controller/channel_plugin_gaps_test.go`（`updateBalanceInRun` 的 `ctx` 参数）、`model/channel_status_test.go`、`service/user_notify_test.go`、`i18n/i18n_test.go`，前端 `features/channels/{lib,components}/__tests__/novelai-*.test.ts(x)`、`components/data-table/layout/__tests__/before-table.test.tsx` | NovelAI 渠道在渠道列表显示 Opus V5 非 Anlas 额度（订阅 % + 购买 %）、订阅、到期、Anlas，额度用完 / 不足 / 订阅失效时有徽章、横幅和筛选，并通知 root（见第二十三节「渠道列表：V5 非 Anlas 额度、订阅与 Anlas」；解析和转发时的记录在定制版自己的 `relay/channel/novelai/{account,billing,adaptor,free,readings}.go` 里）。不改表结构。合并上游时保留：`updateBalanceInRun` 的 NovelAI 分流和 `ctx` 参数、`UpdateChannelBalance` 对 NovelAI 多 KEY 的放行、`channelForReader` 里的 `ShowNovelAIAccount`（返回渠道的地方一律经过 `channelForReader` / `channelsForReader`）、`UpdateChannel` 里的 `KeepNovelAIAccount`、`ClearBalance` 删 `novelai_account`、`GetOtherInfo` 把 `null` 当空 map、三处 `UpdateChannelLocked` 回调里的 `RemapNovelAIAccountKeys` 和之后的余额重算、`channelReadOnlyFields` 里的 `novelai_account`、列表接口的 `novelai_v5` 分流、`DataTablePage` 的 `beforeTable`、渠道表格「列表重新获取后让横幅查询失效」那一行、渠道表格和排序下拉框里的 `channelListSorting`（开着 `novelai_v5` 且没另选排序时请求不带 `sort_by`，由后端按紧急程度排）；上游给渠道列表加新的过滤 / 分页路径时同样处理 `novelai_v5`；上游改 `balance_detail` 结构时确认 NovelAI 写的 `balance_detail`（Anlas 和）仍被识别；上游在 `channelsQueryKeys.lists()` 下加新的缓存或 `setQueriesData` 时，横幅查询键（`channelsQueryKeys.novelaiUsage()`）仍不能放进 `lists()` |
| 新文件 `middleware/no_shared_cache.go`（`NoSharedCache`、`AllowSharedCache`）、`controller/oauth_browser_binding.go`，以及 `router/{api-router,dashboard,relay-router,video-router,task-router,task-plugin-protocol-router,plugin-router}.go`（gzip 之后、TokenAuth 之前挂 `NoSharedCache`；`plugin-router.go` 的 `productionPluginRouteHandlers` 给 JS 任务插件的每个路由挂上）、`middleware/auth.go`（`setDashboardAuthContext` 写 `X-Auth-User-Id`）、`controller/revalidated_response.go`、`controller/fingerprint_log.go`（公开内容改用 `AllowSharedCache`）、`controller/oauth.go`（`oauthFlowPayload.BrowserBinding`；`GenerateOAuthCode` 下发 `new_api_oauth_binding`，`HandleOAuth` 在换取令牌之前校验）、`common/log_text.zh-CN.json`；测试 `router/api_cache_headers_test.go`（新）、`router/access_token_scope_test.go`、`controller/{auth_flow,telegram,security_enrollment,security_account}_test.go`（回调带上发起时的 Cookie） | 个人数据接口禁止任何共享缓存（`Vary: *` 等）、登录后台的响应回显用户编号、OAuth 流程绑定发起的浏览器（见第二十六节）。合并上游时注意：上游新加的 `/api` 路由和 JS 任务插件路由自动受保护；新的公开可缓存接口要调用 `AllowSharedCache`；上游若改 gzip 版本，确认它仍在 `c.Next()` 之前写 `Vary` |
| 新文件 `web/src/lib/response-identity.ts`、`web/src/features/auth/components/account-change-dialog.tsx`，以及 `web/src/lib/{http-client,auth-session,auth-session-sync,api,server-error-message}.ts`、`web/src/stores/auth-store.ts`（`updateUser`）、`web/src/routes/__root.tsx`、`web/src/routes/oauth/$provider.tsx`、`web/src/routes/(auth)/oauth.tsx`、`web/src/features/auth/{api.ts,hooks/use-oauth-login.ts,lib/oauth-callback-mode.ts,components/oauth-callback-screen.tsx}`（最后一个导出 `oauthProviderLabel`）、`web/src/features/profile/{api.ts,types.ts,hooks/use-profile.ts,components/sidebar-modules-card.tsx,components/language-preferences-card.tsx,components/tabs/notification-tab.tsx}`（通知设置的保存传 `expectedUserId`）、`web/src/features/usage-logs/{api.ts,audit/index.tsx}`、`web/src/i18n/static-keys.ts` 和 7 个语言包（9 条新文案）、`web/.oxlintrc.json`（`allowExportNames` 加 `oauthProviderLabel`）；测试 `web/src/lib/__tests__/response-identity.test.ts`（新）、`web/src/lib/auth-session.test.ts`、`web/src/features/profile/__tests__/settings.test.tsx`、`web/src/features/auth/lib/__tests__/oauth-callback-mode.test.ts`、`web/src/features/auth/api.test.ts`，夹具 `web/src/features/security/components/__tests__/privacy-card.test.tsx`、`web/src/features/pricing/__tests__/pricing-page.test.tsx` | 前端丢弃别人的数据并提示、保存设置前核对账号、会话不一致时不再静默换号或重发请求、只完成本标签页发起的 OAuth 登录（见第二十六节）。上游再改 `http-client.ts` 的拦截器、`auth-session.ts` 的刷新或 `auth-store.ts` 时保留：响应头 `X-Auth-User-Id` 与发出请求时的用户核对（读请求加 `_nc` 重试一次，写请求不重发）、401 刷新后不跨账号重发、`AUTH_SESSION_MISMATCH` 只请求一次且不去掉 SID 重试、宣布账号变更后到刷新或重新登录之前 `refreshAuthentication` 不发请求、`applyAuthBundle` 同一 sid 换了用户时拒绝、用 `updateUser` 而不是 `setUser` 改当前用户；上游新增读取 `/api/user/self` 的地方用 `assertOwnUserProfile`，新增 OAuth 登录入口在跳转前调用 `rememberOAuthLoginFlow` |
| 新文件 `model/notice_popup.go`（`notice_images`、`notice_popup_acks` 两张表及读写函数）、`controller/notice_popup.go`（发布、图片上传与访问、确认接口，`liveNoticePopup`、`noticePopupVersion`、节点图片缓存；`noticePopupText` 给出弹窗显示的文字——从控制台公告发布的是快照，否则是系统公告——`liveNoticePopup` 和节点图片缓存的键都用它；`PublishNoticePopup` 的请求体是 `{"notice": …}` 或 `{"announcement_id": N}` 二选一，后者可带 `expected_content`，和保存的内容不同时 409；弹窗内容带 `source`；`announcementLimitMu` 让本节点保存公告列表和字数上限一次只做一个；`GetNoticePopupState` 是开着的页面轮询的当前弹窗接口，它和 `GetStatus` 共用 `noticePopupState` / `state()`），测试 `controller/notice_popup_test.go`、`controller/option_access_test.go`（管理员能看到的设置项加了下面四个新键）；以及 `setting/console_setting/config.go`（`NoticePopupEnabled`、`NoticePopupRevision`、`NoticePopupPublishedAt`、`NoticePopupSource`、`NoticePopupContent`、`NoticePopupAnnouncementId` 六个弹窗字段，控制台公告字数上限 `AnnouncementMaxLength` 及读取它的 `announcementMaxLength()`）、`setting/console_setting/validation.go`（`ValidateAnnouncements` 按传入的上限检查，`EffectiveAnnouncementMaxLength`、`ParseAnnouncementMaxLength`、`LongestAnnouncementLength`、`StoredAnnouncementContent`）、`model/main.go`（`AutoMigrate` 加两张表）、`model/option.go`（`GetStoredOptionValue`）、`controller/misc.go`（`GetStatus` 的 `notice_popup`，用 `popup.state()`）、`controller/option.go`（`UpdateOption` 拒绝 `console_setting.notice_popup_revision`、`console_setting.notice_popup_published_at`、`console_setting.notice_popup_source`、`console_setting.notice_popup_content`、`console_setting.notice_popup_announcement_id`，并检查 `console_setting.announcement_max_length`：1–20000 的整数，不低于数据库里已保存的最长控制台公告；`console_setting.announcements` 按数据库里保存的上限检查）、`controller/user.go`（`buildSelfUserData` 的 `notice_popup_seen_revision`）、`controller/revalidated_response.go`（`serveRevalidatedData`，与 `serveRevalidatedJSON` 共用 `writeRevalidatedBody`）、`controller/audit.go`（两条审计模板）、`router/api-router.go`（6 条路由；`/api` 的 gzip 排除列表加 `.webp`）、`middleware/access_token_routes.go`（确认接口只认浏览器会话；发布、上传两条由 `router/api-router.go` 的权限路由表声明令牌范围）、`router/access_token_scope_test.go`（三条公开路由加入豁免列表）、`router/api_cache_headers_test.go`（弹窗内容列入 `publicRevalidatedPaths`，图片缓存头、确认接口回显用户编号；当前弹窗接口带令牌时也不回显用户编号、保持禁止缓存头、没有 ETag，不列入 `publicRevalidatedPaths`）、`common/log_text.zh-CN.json`（两行日志） | 系统公告或控制台公告发布为强制弹窗、控制台公告的字数上限（见第二十七节），前端部分另列。与第二十六节的禁止共享缓存配合：`GET /api/notice/popup` 是公开的可重新验证内容（`writeRevalidatedBody` 调 `AllowSharedCache`，`no-cache` + ETag）；`GET /api/notice/image/:name` 成功和 304 时用 `middleware.AllowSharedCache` 恢复 `public, max-age=31536000, immutable`（另有 ETag、`nosniff` 和 CSP），404 和 500 保留全套禁止缓存头；`POST /api/user/notice_popup/ack` 由已登录路由带上 `X-Auth-User-Id` 和禁止缓存头；`GET /api/notice/popup/state` 保留 `/api` 默认的禁止缓存头（不调 `AllowSharedCache`、不设 ETag）：地址永远不变，合并上游时不要把它改成和弹窗内容一样的可重新验证内容，否则忽略 `Cache-Control` 的代理缓存会让开着的页面永远看不到新发布。发布、上传两条路由在 `optionPermissionRoutes` 里，要「系统设置：编辑」（`option:write`，个人访问令牌要同名范围），和 `PUT /api/option/` 保存一般设置项要的权限相同（见第二十八节）；上游改它们的守卫时保留这一点 |
| 前端新目录 `web/src/features/notice-popup/`（`constants.ts`、`types.ts`、`api.ts`、`lib/{decision,ack-storage,image-upload}.ts`、`hooks/use-notice-popup-gate.ts`、`components/{notice-popup-gate,notice-popup-dialog}.tsx` 及 `__tests__`），新文件 `web/src/features/system-settings/maintenance/notice-popup-controls.tsx`（另导出两页共用的「以弹窗显示」开关 `NoticePopupSwitch`）、`web/src/features/system-settings/hooks/use-notice-image-uploads.ts`（按字段名通用，系统公告传 `'Notice'`；给出编辑框的粘贴、拖入和 ref，`discardPending` 丢掉还没传完的图片）、`web/src/features/system-settings/components/insert-image-button.tsx`（两个编辑器共用的「插入图片」按钮）、`web/src/features/system-settings/content/{announcement-form-dialog,announcement-max-length-form,announcement-popup}.tsx`（控制台公告的编辑弹窗及图片工具和 `n / 上限` 计数、字数上限设置、发布确认与「弹窗中」标记）；以及 `web/src/features/system-settings/content/{announcements-section.tsx,utils.ts,index.tsx,section-registry.tsx}`（`utils.ts` 的 `effectiveAnnouncementMaxLength`、`effectiveAnnouncementId`、`assignAnnouncementIds`）、`web/src/components/data-table/static/static-row-actions.tsx`（可选的 `menuItems`，显示在「删除」上面）、`web/src/features/dashboard/lib/text.ts`（`getPreviewText` 把图片换成占位文字）和 `dashboard/components/overview/announcements-panel.tsx`、 `web/src/routes/__root.tsx`（`<Toaster>` 后面挂 `<NoticePopupGate />`）、`web/src/features/notice-popup/{types.ts,hooks/use-notice-popup-gate.ts}`（弹窗内容的 `source`：只有系统公告的弹窗关掉时才把铃铛「通知」标成已读）、`web/src/stores/auth-store.ts`（`AuthUser.notice_popup_seen_revision`，门控用 `updateUser` 写回）、`web/src/lib/frontend-cache.ts`（保留键 `newapi:notice-popup:ack`）、`web/src/components/ui/markdown.tsx`、`web/src/components/lazy-markdown.tsx`、`web/src/components/rich-content.tsx`（`strict`，用单独的 DOMPurify 实例）、`web/src/components/markdown-loader.ts`（`getLoadedMarkdown`：渲染器已加载时 `LazyMarkdown` 直接渲染，不经过 `React.lazy`）、`web/src/components/dialog.tsx`（`initialFocus` 可以传元素 ref；`overlayClassName` 传给背景层）、`web/src/components/ui/dialog.tsx`（`DialogContent` 可选的 `overlayClassName`，不传时输出不变）、`web/src/hooks/use-countdown.ts`（`pauseWhenHidden`、`onComplete`）、`web/src/features/system-settings/{api.ts,types.ts,hooks/use-update-option.ts,site/index.tsx,site/section-registry.tsx,maintenance/notice-section.tsx}`、`web/src/features/usage-logs/lib/format.ts`（两条审计模板）、7 个语言包（#53 的 28 条，控制台公告再加 17 条、删 2 条）与 `static-keys.ts`；测试 `web/src/hooks/__tests__/use-countdown.test.ts`、`web/src/components/ui/__tests__/dialog-layout.test.tsx`、`web/src/features/system-settings/maintenance/__tests__/notice-section.test.tsx`、`web/src/components/ui/__tests__/markdown.test.tsx`、`web/src/components/__tests__/rich-content.test.tsx`、`web/src/features/system-settings/content/__tests__/announcements-section.test.tsx`、`web/src/features/dashboard/lib/__tests__/text.test.ts`、`web/src/features/notice-popup/__tests__/notice-popup-gate.test.tsx` | 强制弹窗公告的前端（见第二十七节）：根布局里的门控按 `/api/status` 的 `notice_popup` 决定弹不弹，内容、弹窗和 Markdown 分块都加载好才打开，加载失败不提示也不刷新页面，下一次检查再试；页面在前台时每分钟（切回标签页时立刻，两次至少隔 15 秒）调 `GET /api/notice/popup/state`，和缓存里的 status 不同就强制重取 status；比页面见过的最新版本号（读到的 status，或别的标签页关掉的）更旧的版本号不弹，也不因它重取 status，关掉这样的旧弹窗不覆盖别的标签页已关掉的新版本；因检查而重取 status 失败时不提示；弹窗的背景和内容是 `z-70`，在手机侧边栏（`z-60`）上面；系统公告编辑器的插入/粘贴/拖入图片、预览弹窗、发布为弹窗和开关；控制台公告的发布为弹窗、插入图片和字数上限。合并上游时保留：控制台公告页的编号规则（`content/utils.ts` 的 `effectiveAnnouncementId`）和服务端 `StoredAnnouncementContent` 完全一致，改一边要同时改另一边，上游改回 `id: item.id || idx + 1` 时发布会按错的编号找公告；`StaticRowActions` 的 `menuItems`；`__root.tsx` 里的 `<NoticePopupGate />`；`markdown.tsx` 的 `strict` 净化（不传时输出与上游相同；严格模式的 DOMPurify 实例不能并进默认实例，否则默认渲染也会被去掉 class）；`markdown.tsx` 里传给 `dangerouslySetInnerHTML` 的对象用 `useMemo` 保持不变（React 19 按对象比较，每次父组件重渲染都给新对象会重建整段 DOM：弹窗倒计时每秒一次，焦点、选中的文字和图片都会被重建）；`lazy-markdown.tsx` 在渲染器已加载时直接渲染（`React.lazy` 第一次渲染总会挂起，React 再让骨架屏停留约 300 ms，弹窗锁定的头 0.3 秒就只能看到骨架屏，上游改回总经过 `React.lazy` 时要保留这一分支）；`useCountdown` 的两个可选项，以及每次渲染换一个 `onComplete` 也不重启倒计时的写法；`Dialog` 的 `initialFocus` 类型；`PRESERVED_LOCAL_STORAGE_KEYS` 里的 `newapi:notice-popup:ack`（升级 `FRONTEND_CACHE_VERSION` 时清掉它，所有未登录访客会再弹一次）；`STATUS_RELATED_KEYS` 里的 `console_setting.notice_popup_enabled`；门控只认从网络取到的 status，不能改用 localStorage 里的 `status` 快照；门控把会话或账号变更取消的请求（`isServerErrorCancelled`，含 API 客户端丢弃的上一个账号的响应）当作没加载完而不是失败，加载结束后重新判断，否则换账号后这次页面不会再弹；门控不用 `useQuery`，直接读 query 缓存并在挂载、切回页面和缓存被清空后自己取 status，每分钟的检查也只用普通定时器和已有的 `api` 客户端（`useQuery` 会把 query observer 带进所有页面首次都要下载的分块，多约 2.3 KB gzip），通知 store 也随弹窗一起按需加载，合并上游时不要改回静态引入。`lib/decision.ts` 的不弹列表只有初始化、OAuth 回调（含 `/(auth)/oauth` 微信验证码完成页）、`/chat2link` 和系统设置六个路由，没有前缀规则，登录、注册、找回密码和错误页照常弹；上游给初始化或 OAuth 回调加新路由时，确认这个列表覆盖它们；`components/ui/dialog.tsx` 和 `components/dialog.tsx` 的 `overlayClassName` 以及弹窗的 `z-70` 合并上游时要保留（侧边栏的 `z-60` 不要调低，所有手机控制台页面共用）；编辑器在设置页只读模式（`useSettingsPageReadOnly`，没有「系统设置：编辑」，见第二十八节）下不提供保存，发布、插入图片和开关不可用，粘贴或拖入的图片不上传 |
| 新文件 `web/src/components/layout/components/site-banner.tsx`、`web/src/hooks/use-banner-notice.ts`、`web/src/lib/banner-notice.ts`、`web/src/features/system-settings/maintenance/banner-notice-form.tsx`，以及 `setting/console_setting/{config,validation}.go`（`banner_enabled`、`banner_content`、`LiveBanner`）、`model/option.go`（长度检查）、`controller/{misc,notice_popup}.go`（`banner` 字段）、`authenticated-layout.tsx`、`public-layout.tsx`（`customPage`）、`auth-layout.tsx`、`ui/sidebar.tsx` 和 `styles/theme.css`（`--site-banner-height`）；测试 `notice_popup_test.go` 的 `TestBannerNotice`、`{site-banner,layout-banner,banner-notice-form}.test.tsx`、`banner-notice.test.ts` | 横幅公告（见第三十五节）。上游改这三个布局或侧边栏的高度算式时，要保留减去 `--site-banner-height` 的部分 |
| 新文件 `service/authz/resources_system.go`（`option`、`plugin`、`ops`、`model_audit`、`payment_gateway` 五个资源），以及 `service/authz/{registry,resolver}.go`（`roleHasDefault`：角色默认权限要数据库里的行和代码里的 `DefaultRoles` 同时列出；`subjectDecision`：一次权限表只读一次副管理员标记）、`service/authz/resources_{channel,recharge,task_plugin,audit}.go`（默认角色）、`router/api-router.go`（设置、自定义 OAuth、性能、价格同步、任务插件、请求处理、系统任务、系统信息、模型审计各组改为 `AdminAuth` 加权限路由表，定价写入和清理日志另要 `billing:write`，支付合规确认要 `payment_gateway:write`）、`router/channel-router.go`（查看渠道密钥改为 `channel:secret_view`）、`middleware/auth.go`（`AdminPermissionAuth`，删除 `RootAuth`）、`middleware/access_token_routes.go`（删除改由权限路由声明的静态规则，公开日志改为 `model_audit:read`）、`middleware/header_nav.go`、`middleware/fingerprint_log.go`、`service/access_token_scope.go`（`option`/`plugin`/`ops` 改由 Casbin 目录提供，去掉 `system` 组）、`service/security_verification.go`（查看渠道密钥的二次验证按 `channel:secret_view`）、`controller/option.go`（设置项归属区域 `optionKeyArea` / `optionAccess`：读写支付网关、计费、模型审计、插件的键各要对应权限）、`model/option.go`（`IsPaymentGatewayOptionKey`）、`model/audit_log.go`（兑换码、支付网关两个过滤，`root_info` 按 `ops:read`）、`controller/{log,task,usedata,access_token,request_plugin,fingerprint_public,model_meta,ratio_sync,custom_oauth,user}.go`、`model/{log,usedata_flow,user}.go`；登录设置复核：`common/constants.go`（`PrivilegedSignInReviewRequired`）、`model/option.go`（`PrivilegedSignInReviewOptionKey` 的注册、解析和校验）、`controller/option.go`（`privilegedSignInTrustOptionKeys`，信任项和复核标记在同一次保存里写入）、`controller/custom_oauth.go`、`controller/auth_guard.go`（`privilegedSignInPaused`、`refusePausedPrivilegedSignIn`、`holdPrivilegedSignIns`）、`controller/audit.go`（`recordManageAuditRow`）、`controller/misc.go`（`SendPasswordResetEmail`）、`controller/oauth.go`（`handleOAuthLogin`）、`controller/wechat.go`（`WeChatAuth`）；测试 `controller/auth_guard_test.go`、`service/authz/authz_test.go`、`router/access_token_scope_test.go`、`router/channel_router_test.go`、`router/task_plugin_options_router_test.go`、`router/relay_router_test.go`、`middleware/{auth,header_nav}_test.go`、新文件 `controller/option_access_test.go` 及 `controller/` 里已有的相关测试 | 管理员获得除兑换码和支付网关外的全部控制台，root 仍可在权限表里逐项取消（见第二十八节）。合并上游时：上游新增的 root 专用路由要按区域放进对应的权限路由表（或有意保留为 root 专用并在第二十八节写明）；上游新增的设置项要确认 `optionKeyArea` 的归类，支付相关的键加进 `IsPaymentGatewayOptionKey`，计费相关的加进 `billingOptionKeys`；上游如果在新代码里写 `RootAuth()` 或 `role == root`，改成对应的权限；上游改登录（OIDC、自定义 OAuth、微信）或找回密码时，保留 `privilegedSignInPaused` 的三处检查，新增的、能改身份来源或邮件投递的设置项加进 `privilegedSignInTrustOptionKeys` |
| 新文件 `model/user_access_restrictions.go`（`UserAccessRestrictions`、`ParseUserAccessRestrictions`：存的值不是合法 JSON 时按 `denied_models: ["*"]` 处理并写错误日志；`MatchDeniedModel`、`DeniedModelRuleKey`、`GetAccessRestrictions`：去掉用户自己的分组；`UpdateUserAccessRestrictionsWithTx`）、`service/user_access.go`（`UserAccessRestrictionsFromContext`、`UserDeniedModelRule`：请求名、`FormatMatchingModelName`、`RoutingMatchModelName` 三种名字任一命中即拒绝；`UserModelDenialMessage`、`FilterUserDeniedModels`、`NormalizeUserAccessRestrictions`），以及 `model/user.go`（`users.access_restrictions` 列，`AccessRestrictionsView`，`UpdateWithTx` 的 `Omit` 加上这一列）、`model/user_cache.go`（`UserBase.AccessRestrictions`，`WriteContext` 写入生效的限制）、`model/user_auth_cache.go`（Redis 哈希字段 `AccessRestrictions`，`userCacheSchemaVersion = 3`）、`constant/context_key.go`（`ContextKeyUserAccessRestrictions`）、`service/group_access.go`（`GroupAccessSubject.DeniedGroups`、`GroupAccessDenial.UserDenied`，`CheckGroupAccess` 先查用户禁止的分组再查充值门槛，`GetLockedUsableGroups` 不列出用户禁止的分组，`TokenPinDenialMessage`：管理员 `sk-密钥-渠道ID` 指定的渠道所有分组都被禁止时拒绝）、`service/channel_select.go`（`SelectChannelForRequest` 的指定渠道分支调用 `TokenPinDenialMessage`）、`middleware/auth.go`（`TokenAuth` 的分组检查带上禁止的分组）、`middleware/distributor.go`（选渠道前拒绝被禁止的模型）、`relay/responses_websocket.go`（`checkResponsesWSModelAccess`；`restoreConnectionContext` 的指定渠道分支同样调用 `TokenPinDenialMessage`）、`controller/{user,model,group,pricing,token,relay}.go`（管理员用户视图、`PUT /api/user/`、`/api/user/models`、`/v1/models`、`/api/user/self/groups`、`/api/pricing`、新建和编辑令牌、remix）、`i18n/keys.go` 和三个 yaml（`user_access.model_denied`、`user_access.group_denied`）、`common/log_text.zh-CN.json`；新测试文件 `model/user_access_restrictions_test.go`，扩展 `model/auth_cache_integrity_test.go`、`service/group_access_test.go`、`middleware/{auth,distributor}_test.go`、`controller/{token_auto_groups,model_list,user_manage}_test.go`、`relay/responses_websocket_test.go`；前端新文件 `web/src/features/users/lib/access-restrictions.ts`（`matchDeniedModel` 与后端同一套匹配和测试向量）、`web/src/features/users/components/user-access-restrictions-section.tsx`，以及 `web/src/features/users/{types.ts,lib/index.ts,lib/user-form.ts,components/users-mutate-drawer.tsx,components/users-columns.tsx}`、`web/src/features/usage-logs/audit/lib/audit-details.ts`、`web/src/components/tag-input.tsx`（透传 `id` 和 aria 属性）、`web/src/components/multi-select.tsx`（下拉关闭时按 Esc 不再清空已选值）、7 个语言包（24 条），测试 `web/src/features/users/lib/__tests__/access-restrictions.test.ts`、`web/src/components/multi-select/__tests__/selection.test.tsx`、`web/src/features/users/components/__tests__/{access-restrictions-section,restricted-badge}.test.tsx`、`web/src/features/usage-logs/audit/__tests__/details.test.tsx` | 用户使用限制：禁止某个用户使用指定分组和整个系列的模型（见第二十九节）。合并上游时：上游新增中继入口（新的路由组或不经过 `Distribute` 的提交接口）要确认请求的模型仍经过 `UserModelDenialMessage`；上游改 `UserBase` 或 `writeUserCache` 的 Lua 时保留 `AccessRestrictions` 字段（MAC 覆盖它，漏掉会让受限用户每次都回源数据库）；上游改 `UpdateWithTx` 时保留 `Omit` 里的 `access_restrictions`；上游新增列出模型或分组给用户看的接口时，同样过滤被禁止的模型和分组 |
| `pkg/perf_metrics/types.go`（`atomicBucket` 换成 `hotBucket`：一把锁护住全部计数，外加 `deleted` 标记；`QueryResult` 和 `SummaryAllResult` 加 `bucket_seconds`）、`pkg/perf_metrics/flush.go`（`flushCompletedBuckets` 改名 `flushHotBuckets(now)`，每次写全部热桶、当前这一根也写，删掉 `deleteOldEmptyBucket`；哪些桶已结束按传入的 `now` 判断，测试因此不受分桶边界影响）、`pkg/perf_metrics/metrics.go`（`addHotCounters`；`recentSuccessSeries` 改为 `statusSeries(buckets, bucketSeconds)`，`recentSuccessSampleLimit = 24` 改为 `statusPointLimit = 72`；`querySummaryAll` 多一个分桶大小参数，每个请求只读一次设置）、`pkg/perf_metrics/summary_cache.go`（缓存键带分桶大小，`ClearSummaryCache` 和缓存代数）、`pkg/perf_metrics/outcome.go`（`ClassifyChannelTestOutcome(apiErr, resetStatusCode)`：上游的状态码先按渠道的状态码映射换算（作用在副本上，连接失败不换算），和中继一致）、`setting/perf_metrics_setting/config.go`（默认 `bucket_time` 由 `hour` 改为 `5min`、`flush_interval` 由 5 改为 1）；测试扩展 `pkg/perf_metrics/{metrics,summary}_test.go`（`TestFlushWritesEveryHotBucket`、`TestHotBucketReadingsStayConsistentDuringFlushes`、`TestStatusSeriesWeightsMergedBuckets`、`TestClassifyChannelTestOutcome`、`TestQuerySummaryAllStatusPointsFollowTheBucketSize`、`TestClearSummaryCacheDropsReadingsUnderWay`） | 模型广场状态条按配置的分桶大小（默认 5 分钟）一根，每分钟写库（见第三十节）。所有状态序列（请求的模型、`models[]`、看板）都按 `ts - ts % 分桶秒数` 重新合并、去掉空桶、只留最新 72 根；比配置更粗的旧行（如以前的整点小时行）各自一根。每次刷库把每个热桶的计数先取出清零再累加写入（`UpsertPerfMetric` 本来就是累加），读的一方先读库再读内存，所以一次读取最多少算刚取出的一批、不会重复计算；写库失败时把这批加回去。已结束、取出为空的桶在锁内打上 `deleted` 标记后移出内存，`Record` 碰到这样的桶会重试到新桶上，样本不会落进已移出的桶。合并上游时：上游改 `atomicBucket`、`flushCompletedBuckets`、`deleteOldEmptyBucket` 时保留这里的一把锁加标记和「每次写全部热桶」，不要恢复只写已结束分桶（那样跨节点和重启后的数据又会晚一整根）；上游改 `recentSuccessSeries` 的规则时改进 `statusSeries`；上游改默认设置时保留 `5min` 和 1 分钟。2026-12「状态条拉满」起，状态序列按状态点（`statusPointGrid`）合并：5 分钟桶、6 小时仍是 5 分钟一点，1 分钟桶或更长的窗口合并成更长的点，窗口里最多 72 个点、不再截掉窗口里的数据；比点更粗的旧行落进它开始时间所在的点；`types.go` 的 `SummaryAllResult` 加 `status_point_seconds`、`status_point_count`；`summary_cache.go` 的公开路径改走 `queryStatusSummary`，缓存键去掉小时数和模型名，慢的读取保留更久（见上面 `model/perf_metric.go` 那一行；singleflight、`ClearSummaryCache` 不变）。合并上游时保留按状态点合并 |
| 新文件 `controller/perf_metrics_probe.go`（`ProbePerfMetricsModel`、`perfProbeChannels`、冷却与 singleflight、`recordChannelTestPerf` / `channelTestPerfSamples`、渠道页测试后的限频清缓存 `clearSummaryCacheAfterChannelTest`），以及 `router/api-router.go`（`POST /api/perf-metrics/probe`：单独的路由组，`DisableCache` + `AdminAuth` + `handlePermissionRoute(..., authz.ChannelOperate)`）、`model/perf_metric.go`（`GetEnabledChannelIdsForModel`、`GetEnabledAbilityGroups`）、`common/log_text.zh-CN.json`（检测一行日志）；测试扩展 `controller/channel_test_internal_test.go`（`TestProbePerfMetricsModel`、`TestProbePerfMetricsModelLocalFailuresAndDeadline`、`TestProbePerfMetricsModelTestsByPriority`、`TestProbePerfMetricsModelAnswersWhileRecordingWaitsForTheDatabase`）、`router/access_token_scope_test.go`（`accessTokenHelperRoutes` 加这条路由，`TestPerfMetricsProbeRequiresChannelOperate`）、`model/channel_priority_test.go`（`TestPerfProbeAbilityLookupsDatabaseMatrix`） | 模型详情里管理员的「立即检测」（见第三十节）：对模型的每个已启用渠道（最多 10 个，按优先级从高到低、再按 ID）调用渠道测试原有的 `testChannel`（1.0 起它调用 `runChannelTest`，标明是手动测试），同时最多 3 个，名额在启动循环里按渠道顺序领取（所以先测优先级高的，时限截断的总是最后几个）；结果先写进返回列表，再在锁外查渠道已启用的分组（数据库慢不会拖住到时返回），回来后检测还没返回才按分组各记一个样本；记下了样本就清空本节点的汇总缓存。不改渠道状态、不调 `UpdateResponseTime`，计费和「模型测试」消费日志与渠道页的「测试」完全相同（`testChannel` 及其计费函数没有改动）。合并上游时：上游改 `testChannel` 的签名或 `testResult` 的字段时相应改 `runPerfProbe` 和 `channelTestPerfSamples`；上游改 `service.ResetStatusCode` 或中继套用状态码映射的位置时，相应改 `channelTestPerfSamples` 传给 `ClassifyChannelTestOutcome` 的换算；上游改 `abilities` 表的列名时改这两个查找函数；上游若给 `perfMetricsRoute` 组加了别的中间件，不要把检测路由并进那个组（那个组的 `HeaderNavModulePublicOrUserAuth` 是给公开页面用的），`TestAccessTokenRouteRulesCoverEveryDashboardRoute` 要求这条路由的权限声明恰好一次 |
| `controller/channel-test.go`（1.0 起测试本身在 `runChannelTest` 里，保留 `setUpChannelTestContext`、`exchangeWithChannel`、NovelAI 只读账号、`channelTestTimeout`；本机自己的失败不能按超时禁用渠道）：只有两处——`TestChannel` 在 `testChannel` 返回后立即计算耗时，渠道已启用且请求没有被取消时调用 `recordChannelTestPerf`，记下了样本就调用 `clearSummaryCacheAfterChannelTest()`（每个节点 5 秒内最多清空一次，期间的其余测试在 5 秒结束时合并清空一次，批量测试不会让缓存失效）；`testChannelForHealthCheck` 在原有的 `ctx.Err()` 和 `result.context == nil` 检查之后，测试前渠道是启用的才调用 `recordChannelTestPerf`（用原始结果，不用合成的「响应时间超限」错误），不清缓存。测试 `controller/channel_test_internal_test.go` 的 `TestChannelTestsFeedTheModelStatus` | 渠道页的「测试」和定期渠道测试计入模型广场状态，只算测试时已启用的渠道（见第三十节）。原有的金样测试（消费日志逐字节相同）照旧通过。合并上游时：上游改 `TestChannel` 或 `testChannelForHealthCheck` 时保留这两处调用；上游若把耗时的计算挪到别处，仍要在 `localErr` 提前返回之前算出耗时并记录 |
| `web/src/features/performance-metrics/{types,api}.ts`（`bucket_seconds`、`PerfProbeResult`、`PerfProbeResponse`、`probePerfModel`）、新文件 `web/src/features/pricing/lib/status-bars.ts`（`normalizeBucketSeconds`、`statusBarCount`、`bucketDurationLabel`、`createStatusBarTitle`）和 `web/src/features/pricing/components/model-perf-probe.tsx`，以及 `pricing/components/{model-perf-badge,model-card-grid,model-details-performance,model-details,model-details-uptime-sparkline,model-details-charts}.tsx`、`pricing/lib/model-family.ts`（`pickBestModelPerf` 改为泛型）、`system-settings/integrations/monitoring-settings-section.tsx`（细分桶且保留天数为 0 时的提示）、`system-settings/operations/{section-registry,index}.tsx`（默认 `5min` 和 1）、`web/src/i18n/static-keys.ts`（检测接口的三条服务器提示）和 7 个语言包（11 条）；新测试 `web/src/features/pricing/__tests__/{status-bars,model-perf-probe,perf-refresh,model-details-charts}.test.tsx`、`web/src/features/system-settings/integrations/__tests__/monitoring-settings-section.test.tsx`，并更新 `pricing/__tests__/{model-cards,perf-metrics-error-page,model-variants,model-family-layout}.test.tsx`（汇总的查询键改为 6 小时） | 模型广场前端：状态条按条宽能放下的根数显示最新的点（12–72 根，测不到宽度时 24 根），不足时左边补灰色占位；每根带原生 `title`（起止时间按界面语言经 `toIntlLocale` 格式化，加成功率）；卡片汇总改为 `hours=6`、每分钟刷新，详情抽屉的性能数据也每分钟刷新，这三个查询失败时不弹提示（`errorToast: false`，保留原来的数据或「—」，免得每分钟弹一次）；汇总和抽屉的读取不和已在途的相同请求合并（`disableDuplicate`），检测后的重新读取不会拿到检测前发出的那次请求的结果；一页的型号超过 50 个分批请求时，每个型号的汇总取自点名它的那一批（各批对点名的型号按它自己的柱子计算，对其余型号按时间窗口计算）；抽屉两张图的横轴标签带分钟（延迟图以时间戳为类目，避免同一小时或两天的同一时刻挤在一个类目里），延迟图鼠标在点上和在点之间时的提示标题都是「时:分」；「立即检测」只对有「渠道管理：运维渠道」权限的管理员显示。合并上游时：上游改这些组件时保留按宽度取根数、`bucket_seconds` 的使用、60 秒刷新和不弹提示；上游改抽屉的图表时保留带分钟的标签和两种提示的格式。2026-12「状态条拉满」（见第三十节）：新文件 `web/src/features/pricing/hooks/use-perf-summary.ts`（`useModelSquarePerfSummary`：键 `['perf-metrics-summary', 6]`、不带模型名、`staleTime` 和刷新 60 秒、`gcTime` 30 分钟、不重试、不弹提示）和 `pricing/components/status-strip.tsx`（`StatusBars`：卡片和抽屉共用的一排柱子）；`pricing/index.tsx` 在页面挂载时就发汇总请求（和价格同时），`ModelCardGrid` 不再自己请求（删掉分批的 `fetchRecentPerfSummary`），改收 `perfSummary` / `perfPending`，只用 `models[]`；`lib/status-bars.ts` 删掉 `statusBarCount`，新增 `statusPointGrid`（Go 的镜像）、`resolveStatusGrid`、`maxStatusSlots`、`statusSlotLayout`（`SLOT_MERGE_LADDER`）、`buildStatusSlots`（按整段对齐、取平均、没有点为空）、`formatStatusDuration`，`createStatusBarTitle` 多「无请求」，`StatusWindowContext` 加点长、点数、`windowEnd` 和 `pending`；`model-perf-badge.tsx` 柱子 18 px、间隔 2 px、按宽度取根数、加载中显示 `Skeleton`，成功率、延迟、吞吐固定留 7、6、8 个字符宽，数字到了状态条不变窄、「详情」不换行；没有请求的柱子用 `bg-muted-foreground/30`（`bg-muted` 和卡片底色几乎一样，看上去像没画）；`perfPending` 只在第一次有结果之前为真（`!isFetched`），一直失败时保持「—」，不会每分钟闪一次占位；`ModelCardGrid` 在 `model_names_ignore_case` 为真时按不分大小写给没有存过的写法找数据；新文件 `web/src/lib/visitor-request.ts`（`getForVisitors`：没登录时 401 / 403 不刷新会话、不弹「会话已过期」、不强制跳登录页，`getPricing` 和 `getPerfMetricsSummary` 共用）；`model-details-uptime-sparkline.tsx` 改为 24 根 1 小时（窄时 12 根 2 小时），去掉 `size`、`bucketSeconds` 和按成功率变矮，读屏名称改为翻译过的「最近 24 小时成功率：…」（原来是写死的英文「30 day uptime」），`windowEnd` 由 `model-details-performance.tsx` 传 `window_end`；`performance-metrics/{types,api}.ts`（`status_point_seconds`、`status_point_count`、`model_names_ignore_case`，`getPerfMetricsSummary` 去掉 `recentModels`）；7 个语言包（说明文字换新、加「无请求」「{{count}} 小时」「{{count}} 分钟」「最近 {{hours}} 小时成功率：{{rate}}」）。测试：`pricing/__tests__/{status-bars,perf-refresh}.test.tsx` 重写（共用向量、按宽度的根数、灰色和标题、加载占位、数字的固定宽度；页面级的请求时机、翻页不再请求、每分钟刷新不清空、一直失败时保持「—」、6 分钟后回来立即显示），更新 `pricing/__tests__/{model-cards,perf-metrics-error-page,model-perf-probe,model-variants,model-family-layout,pricing-session-redirect}.test.tsx`。合并上游时保留：页面级、不带名字的查询和它的 `gcTime`，按宽度取根数和平均规则，共用的 `StatusBars` 和它的灰色，`getForVisitors` |
| `pkg/perf_metrics/outcome.go`（`ClassifyRelayOutcome`、`ClassifyChannelTestOutcome` 改为宽松判定：上游的回答由 `classifyAnswer` 判断——密钥/权限/额度/限流/过载/服务器错误/`model_not_found` 一类的错误码优先算失败，其次消息里的 `api key not valid`、`api key expired`、`api_key_invalid`、`incorrect api key`、`invalid api key` 和「自动禁用关键词」算失败，再其次错误码本身指明的拒绝（`context_length_exceeded`、内容过滤、`violation_fee.*` 等，不含 `invalid_request_error` 这类泛泛的类型）算成功，然后 401/402/403/408/429/5xx 算失败，再然后拒绝类错误码或类型和 400/405/409/413/415/422 算成功，其余算失败；`classifyUpstreamError` 读中继留在错误上的 `relaycommon.UpstreamAnswer`（错误文字之外的上游消息，`empty_response` 是否是 Gemini 的正常回答：是才算成功）；`classifyAPIError`、`isLocalRejection`、`isChannelSelectionFailure`（重试找不到渠道或密钥时按 `info.LastError` 判断，没有上一次尝试就不计）；流按「收到过上游的数据事件」判断（1.0 起是 `info.HasSendResponse() || info.ReceivedResponseCount > 0`：上游把首字时间改成第一段有内容的输出，单看 `HasSendResponse()` 不够了）：截断、超时、读错误、软错误和 `upstream_stream_interrupted` / 本站自己的流内错误（`StreamOutcome.GatewayFailure`，不按错误类型 `new_api_error` 猜，因为上游是另一个 new-api 时它的错误也是这个类型）在有数据时算成功，没有数据时算失败，上游明确发来的错误事件按 `classifyAnswer` 判断；`PerformanceBusinessRejection`（内容拒绝）由不计改为成功）、`relay/common/stream_status.go`（导出 `StreamInterruptedErrorCode`，`relay/helper/stream_error.go` 的 `streamInterruptedCode` 改用它，值不变；`Interrupted` 的注释；`MarkGatewayFailed` 和 `StreamOutcome.GatewayFailure`，由 `relay/helper/stream_result.go` 的 `StreamResult.Error` 对本站自己的错误（`new_api_error` 类型的 `NewAPIError`）调用）、新文件 `relay/common/upstream_answer.go`（`UpstreamAnswer`、`KeepUpstreamMessage`、`MarkEmptyAnswer`：包在错误外面，文字不变，客户端和日志看到的都不变）、`service/error.go`（`RelayErrorHandler` 解析不了的 JSON 数组错误体，把第一个元素的消息用 `KeepUpstreamMessage` 留给状态判断）、`relay/channel/gemini/relay-gemini.go` 和 `relay_responses.go`（没有候选时，带 `usageMetadata` 且没有 `error` 的回答 `MarkEmptyAnswer`）、`controller/perf_metrics_probe.go`（检测结果新增 `counts_as_success`：计入状态时按判定是否算成功）（注释）、`pkg/perf_metrics/metrics.go`（`statusWindowStart`；`QuerySummaryAll` 读 `GetStatusWindowHours()`，`querySummaryAll` 多一个 `windowHours` 参数，去掉 `recentSuccessHistoryHours`（7 天回看）：请求的模型的状态历史只查窗口内，窗口内没有点的请求模型从窗口开始算（因此不出现在 `models[]`），每个 `models[].recent_success_series` 截到窗口内；结果带 `StatusWindowHours`）、`pkg/perf_metrics/summary_cache.go`（缓存键和 singleflight 键带窗口小时数，每个请求只读一次设置）、`pkg/perf_metrics/types.go`（`SummaryAllResult.status_window_hours`）、`setting/perf_metrics_setting/config.go`（`status_window_hours` 默认 6、`GetStatusWindowHours`（1–168 以外按 6）、`ParseStatusWindowHours`）、`controller/option.go`（`perf_metrics_setting.status_window_hours` 保存前校验 1–168 的整数并存成规范的整数文本）；测试：`pkg/perf_metrics/metrics_test.go`（`TestClassifyRelayOutcome` 一张表覆盖全部规则，含 401/402/403/429/503 带 `invalid_request_error`、xAI 和 Gemini 数组的密钥错误、上游 new-api 的流内错误、没有回答的 200，`TestClassifyChannelTestOutcome` 改期望；`TestPerformanceAggregationAndFlush` 用 168 小时窗口，本站自己的拒绝代替上游 400）、`pkg/perf_metrics/summary_test.go`（参照实现 `querySummaryAllReference` 带窗口，随机比对时窗口取 1/6/24/168；新增 `TestQuerySummaryAllStatusWindow`；缓存按窗口分开）、`controller/channel_test_internal_test.go`（立即检测：上游 400、映射成 400 的 500 计为成功）、`controller/responses_websocket_test.go`（Responses：输出后被截断的流、流里的 `context_length_exceeded` 错误事件、上游 400 都计为成功）、`controller/model_square_option_test.go`（`TestUpdateOptionStatusWindowHours`）、`service/error_test.go`（`TestRelayErrorHandlerAnswersReachTheModelStatus`）、`relay/channel/gemini/relay_gemini_usage_test.go`（`TestGeminiAnswersWithoutCandidatesInTheModelStatus`）、`relay/helper/stream_scanner_test.go`（`TestStreamResultTellsGatewayErrorsFromUpstreamEvents`） | 模型广场成功率放宽、状态条只看最近 N 小时（默认 6，见第三十节）。只改性能指标的分类和汇总：计费、重试、渠道禁用、日志和返回给客户端的内容不变，没有数据库结构变化。合并上游时：上游改 `ClassifyRelayOutcome`、流的结束状态（`StreamStatus`、`ReportStreamInterruption`）或错误码时，保留「收到过上游数据就算成功」「上游 400 一类拒绝算成功、但带密钥/余额标记的算失败」「401/403/429/5xx 即使带 `invalid_request_error` 也算失败」「重试找不到渠道时按上一次回答」，`TestClassifyRelayOutcome` 必须通过；上游改 `RelayErrorHandler`、Gemini 的两个处理函数或 `StreamResult.Error` 时保留 `KeepUpstreamMessage` / `MarkEmptyAnswer` / `MarkGatewayFailed` 这三处，对应的三个测试必须通过；上游改汇总时先把新规则改进带窗口的 `querySummaryAllReference`；上游给汇总加参数时缓存键要带上。2026-12 起窗口开始由 `statusWindowStart` 按状态点网格算（见上面 `statusPointGrid` 那一行），5 分钟桶、6 小时的结果不变。上游在 `classifyFailure` 里加的规则要改写进 `isLocalRejection` 或 `classifyAnswer`；上游对新的结束原因调用 `MarkFailed` 时，把它加进 `upstreamRejectionCodes`（1.0 加了 Gemini 的 5 个） |
| `setting/perf_metrics_setting/config.go`（`idle_status_gray`、`GetIdleStatusColor`：指标关闭时为空）、`pkg/perf_metrics/{types,metrics,summary_cache}.go`（`idle_status_color`；`QuerySummaryAllCached` 在取出缓存之后填，不进缓存键）、`web/src/features/pricing/lib/status-bars.ts`（`StatusWindow.idleColor`）、`pricing/components/{status-strip,model-perf-badge,model-card-grid,model-details,model-details-performance,model-details-uptime-sparkline}.tsx`、`performance-metrics/types.ts`、`system-settings/{types.ts,operations/{index,section-registry}.tsx,integrations/monitoring-settings-section.tsx}`（开关，设置改为每行三项）和 7 个语言包（5 条）；测试 `pkg/perf_metrics/summary_test.go` 的 `TestIdleStatusColorFollowsTheSetting`、`pricing/__tests__/{status-bars,model-cards,model-perf-probe,model-details-page}.test.tsx`、`monitoring-settings-section.test.tsx` | 没有请求的时段默认绿色，可在后台改成灰色（见第三十节）。合并上游时保留：服务器不返回颜色时画灰色和「—」，绿色时没有请求的地方写「暂无异常」、不显示延迟和吞吐，灰色时写「无请求」和「—」，两种情况都不显示编造的百分比 |
| `model/invite_abuse.go`（`recordInviteAbuseBan` 不再写用户日志；`DeleteInviteAbuseUserLogs` 删除旧版本写过的）、`service/invite_abuse_task.go`（主节点启动时在后台删一次）、`model/audit_log.go`（`SelfView` 不返回 `user.invite_abuse_ban`）、`common/log_text.zh-CN.json`（2 条）、7 个语言包和 `static-keys.ts`（删掉 2 条）；测试 `model/invite_abuse_test.go` 的「the user is not told why」 | 邀请滥用封禁的原因只给管理员看（见第十七节末尾）。合并上游时保留 |
| `service/security_verification.go`（`StepUpWindow`、`GetVerificationRequirements` / `GetVerificationCeremonies` / `stepUpWindowLeft` / `changesOwnAccount`、`admin.user.batch`）、`model/user_session.go`（`verified_at`、`verified_method` 两列，`RecordSessionVerification`、`GetSessionVerification`，`AdvanceUserSessionAuthVersion` 清零）、`controller/secure_verification.go`（`VerifyRecentSession`）、`router/api-router.go` 和 `middleware/access_token_routes.go`（`POST /api/verify/session`、`POST /api/user/manage/batch`）、前端 `features/auth/secure-verification/`；测试 `controller/security_enrollment_test.go` 的 `TestStepUpWindow*`、`verification-flow.test.tsx` | 二次验证 30 分钟内不重复（见第三十三节）。上游原来有 `session` 方法的常量和前端分支，没有后端实现；合并上游时如果上游实现了自己的，要保留这里的范围和拒绝条件 |
| 新文件 `controller/user_batch.go`、`web/src/features/users/{components/users-batch-dialog.tsx,lib/batch.ts}`，以及 `controller/user.go`（抽出 `changeUserStatus`、`deleteUserAccount`）、`model/invite_abuse.go`（`LinkedInviteAbuseUserIds`）、`model/user.go`（列表的 `linked_ban_count`）、`features/users/components/{data-table-bulk-actions,data-table-row-actions,users-columns,users-provider,users-table}.tsx`；测试 `user_manage_test.go` 的 `TestManageUserBatch*`、`batch-actions.test.tsx` | 用户列表的批量启用、禁用、删除和连带解封（见第三十三节）。上游的多选工具栏是空的 |
| `web/src/features/system-settings/integrations/monitoring-settings-section.tsx`（「状态条时间范围（小时）」输入框，复用 `integerRangeSchema`，指标关闭时禁用）、`system-settings/{types.ts,operations/index.tsx,operations/section-registry.tsx}`（默认 6）、`web/src/features/performance-metrics/types.ts`（`status_window_hours`；检测结果的 `counts_as_success`）、`pricing/components/model-perf-probe.tsx`（`counts_as_success` 为真而测试失败的渠道标「已回答（上游拒绝）」并算进成功数）、`pricing/components/model-card-grid.tsx`（随 `bucket_seconds` 一起传给卡片）、`pricing/components/model-perf-badge.tsx`（说明文字写明最近 N 小时和新的判定，服务器没返回时按 6）、`pricing/components/model-details-performance.tsx`（可用率说明换成新的判定）、7 个语言文件；测试 `system-settings/integrations/__tests__/monitoring-settings-section.test.tsx`、`pricing/__tests__/status-bars.test.tsx` | 设置页可改时间范围，卡片和抽屉的说明与新规则一致。合并上游时保留 `status_window_hours` 的传递和这两段说明文字。2026-12 起设置页的说明改为「分成最多 72 个时段」（不再说只统计最新的 72 个有请求的时段） |
| 新文件 `setting/operation_setting/topup_promotion_setting.go`（`payment_setting.topup_promotions` 的结构，`NormalizeTopUpPromotionsInput`：保存时补 id 并规范化，`ValidateTopUpPromotionsOption`，原子快照 `LoadTopUpPromotions` / `LiveTopUpPromotions`，选优惠的纯函数 `SelectTopUpPromotion`，1.0 起不再区分支付方式）和测试 `topup_promotion_setting_test.go`（共用向量 V1–V24、校验与规范化），以及 `model/option.go`（默认值 `[]`、保存前校验、`handleConfigUpdate` 里加载）、`controller/option.go`（`UpdateOption` 保存前规范化） | 「充值活动」设置（第三十一节）：整份活动列表存为一个选项键，`payment_setting.` 前缀使它和支付网关同权限；保存时服务器分配 id 并校验，库里的值坏了时不生效、继续用之前的列表 |
| `controller/topup_epay_check.go`、`controller/topup.go`（`EpayNotify` 和新的 `EpayReturn` 共用 `settleEpayCallback`，里面用 `epayReportTerms`；充值的跳转地址改为 `/api/user/epay/return`）、`router/api-router.go`、`controller/system_task_handlers.go`、`model/topup.go`（`UnpaidEpayOrders`；`TopUp` 和 `SubscriptionOrder` 的 `epay_checked_at` 列、`create_time` 索引）、`model/system_task.go`、`setting/operation_setting/payment_setting.go`（`EpayAutoCheck`）；`web/src/features/system-settings/integrations/payment-settings-section.tsx`、`web/src/features/system-info/constants.ts` | 易支付通知丢了也能自动到账（第五十五节）。上游如果自己加了易支付查单，比较后只留一个，避免两边都查。测试是 `controller/topup_epay_check_test.go` |
| `model/topup.go`（`LatePaymentTerms`、`settleTopUpCredit`、`storeCredit`，五个入账函数都改为调用它，四个支付回调用的函数多一个 `late` 参数）、`controller/topup.go`（`latePaymentTerms`、`shownQuote`）、`controller/topup_{stripe,waffo,waffo_pancake}.go` 的下单和回调、`setting/operation_setting/payment_setting.go`（`OrderPriceMinutes`）、`model/option.go`；`web/src/features/wallet/`（`use-promotion-refresh.ts`、`index.tsx`、三个支付 hook、`payment-confirm-dialog.tsx`）、`web/src/features/system-settings/integrations/payment-settings-section.tsx` | 改价后付款的旧订单按付款时的价格到账，页面上的旧价格不能下单（第五十四节）。上游改入账函数时保留 `settleTopUpCredit`；新增支付方式时，下单要调用 `refuseChangedQuote`，回调要先取 `latePaymentTerms`，并在里面加上它的价格算法。测试是 `TestLatePaymentIsCreditedAtTheCurrentPrice`、`TestLatePaymentTermsOfEveryGateway`、`TestPaymentIsRefusedWhenTheShownQuoteChanged` 和 `web/src/features/wallet/__tests__/price-change.test.tsx` |
| `model/topup.go`（`TopUp` 的 9 个 `promotion_*` 列、`SetPromotion`、`GetTopUpPromotionHistory`、`settleTopUpPromotion`、`topUpSuccessLogContent`；`RechargeEpay`、`Recharge`、`RechargeWaffo`、`RechargeWaffoPancake`、`ManualCompleteTopUp` 先用上游 1.0 的 `creditedQuota()` 取下单时记下的到账额度（不含赠送），再经 `settleTopUpPromotion` 加上赠送、经 `creditTopUpOrder` 入账，`RechargeCreem` 不参加活动，其余一样）、`model/main.go`（`addTopUpPromotionColumns`）、`model/log.go`（`RecordLog`、`RecordTopupLog` 的内容可以有多段）、`common/log_text.zh-CN.json`（5 行），测试 `model/topup_test.go` | 下单时把选中的活动优惠快照到订单上，到账只看快照（超过保留时间才付款的除外，见第五十四节）：先锁订单行再锁用户行，再查这个优惠是否已用过、用户是否已有别的成功充值；赠送额度单独一列，不计入任何累计充值；充值日志多一段说明优惠是否生效。MySQL / PostgreSQL 在 AutoMigrate 之前用一条 `ALTER TABLE` 加齐新列（整型列用 `bigint`，和 AutoMigrate 新建表时一致），SQLite 交给 AutoMigrate。上游把直接入账的写法带回来时能编译，但不返利、不算活动。判断「充值过」要写 `amount > 0 OR credit_quota > 0`（`model/topup.go`、`model/bonus.go`、`model/group_access.go`）：不是整数份的 Tokens 充值，上游把 `amount` 存成 0 |
| `controller/topup.go`（`resolveTopUpPromotion`、`writeTopUpQuote`、`GetTopUpInfo` 的 `promotions`；1.0 起选中的优惠存在上游的 `topUpQuantity` 里，报价和收款（`paymentTerms`、`payMoney`）、钱包上限（`checkedTopUpQuantity`，含赠送）、下单（`pendingOrder`）都从这里取）、`controller/topup_stripe.go`（`quoteStripeTopUp`）、`controller/topup_waffo.go`、`controller/topup_waffo_pancake.go`，测试 `controller/topup_quota_limit_test.go`、`controller/option_access_test.go`、`controller/topup_waffo_pancake_test.go` | 报价和下单用同一个函数选优惠，下单时重新选、不信任页面；所有按金额充值的支付方式都用折扣和赠送；没有进行中的活动时不查数据库；`GetTopUpInfo` 读用户的活动记录失败时只是不带 `promotions`（服务器日志记一行），其余充值信息照常返回，报价和下单照旧拒绝。上游新增支付方式时用 `pendingOrder` 下单，否则订单不记活动。上游的测试调用 `parseTopUpQuantity`、`quoteStripeTopUp` 时要多传一个用户 ID，Pancake 的用例要先关掉手续费转嫁 |
| 新文件 `web/src/features/system-settings/billing/{topup-promotions.ts,topup-promotions-section.tsx,topup-promotion-dialog.tsx,topup-promotion-offer-fields.tsx}` 和测试 `web/src/features/system-settings/__tests__/topup-promotions.test.tsx`，以及 `billing/{section-meta.ts,section-registry.tsx,index.tsx}`、`system-settings/types.ts`、`__tests__/section-meta.test.tsx` | 系统设置 → 计费与支付 →「充值活动」（在「支付网关」之后，查看和保存都要支付网关权限）：活动列表、新增 / 编辑对话框、删除确认；保存整份列表后重新读取服务器分配的 id |
| 新文件 `web/src/features/wallet/lib/promotion.ts`（和后端同一选择规则，精确小数比较；`promotionBonusQuota` 按后端算法把赠送换算成额度，设置对话框用它校验）、`web/src/features/wallet/components/{preset-amount-button,topup-promotions-banner,promotion-quote-details,promotion-offer-tags}.tsx`、`web/src/features/wallet/hooks/use-promotion-refresh.ts`，以及 `wallet/{types.ts,index.tsx,lib/index.ts,lib/billing.ts}`、`wallet/hooks/{index.ts,use-payment.ts,use-topup-info.ts}`、`wallet/components/recharge-form-card.tsx`、`wallet/components/dialogs/{payment-confirm-dialog,billing-history-dialog}.tsx`，测试 `wallet/lib/__tests__/promotion-selection.test.ts`、`wallet/__tests__/{promotions,billing-history,promotion-refresh}.test.tsx`、`wallet/hooks/use-payment.test.ts` | 钱包页的活动横幅、档位上的优惠标签，报价和确认框里的实付 / 到账 / 其中赠送，账单记录里订单的活动和是否生效；连续改金额时只采用最新一次报价，等报价时活动说明占着位置不跳动；切回页面或活动到点时静默重新读取（`useTopupInfo().refresh`）并重新报价。`use-payment.ts` 保留 `requestPaymentQuote`（金额和活动一起返回），上游的 `requestPaymentAmount` 不要合并回来；1.0 起 `promotion.ts` 不再区分 Stripe |
| `web/src/components/datetime-picker.tsx`（可选的 `label`；把 `FormControl` 给的 `id`、`aria-describedby`、`aria-invalid` 交给日期按钮）、`web/src/lib/time.ts`（`formatTimestampWithUtcOffset`、`getLocalTimeZoneLabel`） | 充值活动对话框的开始 / 结束时间能被读屏区分、报错能读出来，时间都带时区。不传 `label` 的地方日期按钮的名称和以前一样（就是按钮上的日期或占位文字）；上游改这个组件时保留这几个属性 |
| `model/redemption.go`（`Redeem`、`ErrRedeemedBefore`）、`controller/user.go`（`TopUp`、`topUpLock` 改成排队等待）、`web/src/features/wallet/{hooks/use-redemption.ts,index.tsx,types.ts}`、`web/src/i18n/`；测试 `model/redemption_test.go`、`web/src/features/wallet/__tests__/redemption.test.tsx` | 兑换码已到账却显示「兑换失败」：网络断开时浏览器会把同一个请求再发一次，第二次以前会报失败。现在同一个用户再次提交自己兑换过的码，接口返回成功、`data` 为 0、`already_redeemed` 为当时到账的额度，不会重复到账；别人兑换过的码仍然只报失败。没收到结果时页面会自动再确认一次 |
| 新文件 `model/invite_commission.go`（`invite_commissions` 表、`recordInviteCommissionTx`、`grantInviteeCommissions`、`GrantPendingInviteCommissions`）、`setting/operation_setting/invite_commission.go`（四个 `InviteCommission*` 选项）、`model/invite_commission_revoke.go` 和 `service/invite_commission_cli.go`（`main.go` 里的 `invite-commission revoke` 命令），以及 `model/topup.go`（`creditTopUpOrder`：六条充值入账都经过它，**不要改回 `creditTopUpQuota`**，改回去能编译，但那种支付方式就不再返利）、`model/redemption.go`（`Redeem` 里调用 `recordInviteCommissionTx`）、`model/subscription.go`（`CompleteSubscriptionOrder` 里记录和发放，`subscriptionPaidQuota`）、`model/user_cache.go`（`syncCreditUserQuotaCache` 里发放）、`model/invite_reward.go`（只有返利时也计邀请人数）、`model/bonus.go`（`invite` 的 5 个 `commission_*` 字段）、`service/bonus_expiry_task.go`（每分钟补发）、`model/{main,option}.go`、`controller/option.go`（`decodeOptionGroup`、`saveOptionGroup`、`UpdateInviteCommissionOptions`）、`router/api-router.go`、`web/src/features/system-settings/{general/invite-commission-fields.tsx,general/quota-settings-section.tsx,utils/reward-fields.ts,hooks/use-update-option.ts,api.ts}`、`web/src/features/wallet/{types.ts,components/affiliate-rewards-card.tsx}`；测试 `model/invite_commission_test.go`（每条入账路径各有一例） | 邀请返利（第三十四节） |
| 新文件 `middleware/token-rate-limit.go`（`TokenRateLimit`、滑动窗口脚本）、`web/src/features/keys/components/api-key-rate-limit-fields.tsx`，以及 `model/token.go`（`RateLimitCount`、`RateLimitMinutes` 两列，`SetRateLimit`，`Update` 的列名单）、`model/token_cache.go`（缓存脚本多两个参数）、`controller/token.go`、`middleware/auth.go`（写进请求上下文）、`controller/responses_websocket.go`、`router/{relay-router,plugin-router,task-router,task-plugin-protocol-router,video-router}.go`（**每条提交模型请求的路由在 `TokenAuth` 之后、`Distribute` 之前都有 `TokenRateLimit()`，上游加了新的提交路由时也要加上**；Midjourney 的路由拆成读取和提交两组）、`i18n/keys.go` 和三个 `i18n/locales/*.yaml`、`web/src/features/keys/{types.ts,lib/api-key-form.ts,components/api-keys-cells.tsx,components/api-keys-columns.tsx,components/api-keys-table.tsx,components/api-keys-mutate-drawer.tsx}`；插件原生路由只提交的先查令牌、再查站点，带查询的相反；测试 `TestSubmitRoutesApplyTheTokenRateLimit`（主路由，路径是写死的清单，新路由要手动加进去）、`TestNativePluginRoutesApplyTheTokenRateLimit`（插件原生路由）、`TestResponsesWSRequestRunnerAppliesTheTokenRateLimit`（WebSocket） | 用户给自己的令牌设置速率限制（第三十六节） |
| 新文件 `model/empty_refund.go`（`empty_refunds`、`empty_refund_logs` 两张表，`emptyRefundQuota` 决定一条日志退不退）、`model/empty_refund_import.go` 和 `service/empty_refund_cli.go`（`main.go` 里的 `empty-refund import`、`empty-refund take-back` 和 `empty-refund user` 命令，和 `invite-commission` 共用 `service/invite_commission_cli.go` 的 `openDatabasesForCLI`）、`setting/operation_setting/empty_refund_setting.go`（七个 `empty_refund_setting.*` 选项）、`service/empty_answer.go`（`NoteAnswerOutput`、`requestAnswered`）、`controller/empty_refund.go`、`web/src/features/empty-refund/`、`web/src/routes/_authenticated/empty-refund/index.tsx`、`web/src/features/system-settings/billing/{empty-refund-section,empty-refund-overview}.tsx`，以及 `relay/helper/stream_scanner.go`、`service/http.go`（`IOCopyBytesGracefully`）、`relay/responses_websocket.go` 各一处 `NoteAnswerOutput`（**上游改这三处时要保留**，少一处就会把有回答的请求当成空回退款；WebSocket 里还有 `generate: false` 的判断）、`service/{text_quota,quota}.go`（写 `admin_info.answered`）、`controller/relay.go`（换渠道重试前清掉这个标记）、`constant/context_key.go`、`model/{main,option}.go`、`controller/{option,misc,audit}.go`、`router/api-router.go`、`middleware/access_token_routes.go`、`pkg/jsplugin/host.go`、`pluginkit/host.go`（页面地址不让插件占用）、`common/log_text.zh-CN.json`、`web/src/routeTree.gen.ts`、`web/src/hooks/use-sidebar-data.ts`、`web/src/features/system-settings/{billing/section-meta.ts,billing/section-registry.tsx,billing/index.tsx,types.ts,api.ts,hooks/use-update-option.ts,utils/numeric-field.ts}`、`web/src/features/usage-logs/{components/columns/common-logs-columns.tsx,lib/format.ts}`、`web/src/i18n/`；测试 `model/empty_refund_test.go`、`service/empty_answer_test.go`、`TestConsumeLogSaysWhetherTheRequestWasAnswered`（真实请求走一遍，检查日志里的 `answered`）、`TestResponsesWebSocketLogsARequestForNoOutputAsAnswered` | 空回退款（第三十七节） |
| 新文件 `model/outage_refund.go`（表 `outage_refunds`；退过的请求记在 `empty_refund_logs`，`refund_id` 是负数）、`service/outage_refund_cli.go`（`main.go` 里的 `outage-refund` 命令），以及 `model/empty_refund.go`（`addRefundQuotaTx`）、`model/main.go`、`common/log_text.zh-CN.json`、`web/src/i18n/`；测试在 `model/empty_refund_test.go` | 故障退款和补偿（第三十七节） |
| `setting/operation_setting/quota_setting.go`（`EnableSubscriptionBalancePay`，默认关）、`model/subscription.go`（`PurchaseSubscriptionWithBalance` 开头的检查；管理员分配不受限购限制）、`controller/subscription.go`（`GetSubscriptionPlans` 关闭时把 `allow_balance_pay` 返回成 `false`）、新文件 `web/src/features/subscriptions/components/dialogs/assign-plan-dialog.tsx`、`web/src/features/subscriptions/{types.ts,components/data-table-row-actions.tsx,components/subscriptions-dialogs.tsx,components/subscriptions-provider.tsx,components/subscriptions-mutate-drawer.tsx,components/dialogs/subscription-purchase-dialog.tsx}`、`web/src/features/system-settings/{types.ts,billing/index.tsx,billing/section-registry.tsx,general/quota-settings-section.tsx}`、`web/src/i18n/`；测试 `model/bonus_test.go`、`web/src/features/subscriptions/components/__tests__/subscription-plans.test.tsx` | 余额不能买订阅、手动分配套餐（第三十八节）；禁用的套餐只给订阅过它的用户看：`controller/subscription.go` 的 `GetSubscriptionSelf` 多返回 `plans`，`web/src/features/wallet/components/subscription-plans-card.tsx` 用它显示「已停售」的套餐和订阅名称，测试是 `TestDisabledPlanIsShownToItsSubscribersOnly` |
| `model/pricing.go`（`GetPricing` 在后台读取，卡住时先用上一份；`updatePricing` 建好整份列表再一次换上）、`pkg/perf_metrics/summary_cache.go`（同上，另加「3 秒没结果再读一次」）、`web/src/lib/http-client.ts`（`askAgainWhenSlow`：5 秒没有结果再发一次） | 见第三十九节。上游在 `updatePricing` 里新增的全局变量也要改成先放进局部变量、最后在 `pricingStateLock` 下一起换上，否则别人会读到只建了一半的列表（1.0 的 `pricingScopes` 放在 `pricingList.scopes`，和同一时刻的 `plugins` 一起；`price()` 只能用这两个字段，不能再取当前的插件，`pricingIsFresh` 会比较插件变了没有）。新增只读列表接口时可以带上 `askAgainWhenSlow`，会改数据的 GET 不能带 |
| `service/group.go`（`SelectableGroups`）、`controller/group.go`（`GetGroups` 的 `?selectable=true`）、`web/src/features/users/api.ts`（`getSelectableGroups`）、`web/src/features/usage-logs/components/common-logs-filter-bar.tsx`；测试 `service/group_auto_groups_test.go`、`web/src/features/usage-logs/components/__tests__/group-filter.test.tsx` | 管理员看使用日志时，分组筛选只列用户能选的分组（包括只给某些用户分组开放的），下架的不列出来；要查下架分组的旧日志，直接输入分组名。渠道、用户等页面仍然列出全部分组 |
| 新文件 `model/mysql_dial.go`（在 `init` 里用 `mysql.RegisterDialContext("tcp", …)` 接管 MySQL 的连接）、`common/tcp.go`、`common/tcp_linux.go`、`common/tcp_other.go`（`NewSilenceLimitedDialer`，数据库和 `service/http_client.go` 的 `newUpstreamDialer` 都用；时限内必须探测好几次，否则丢一个包就会切断正常的连接）、`model/main.go`（`mysqlConnector`：登录的时限，连不上、登录不成的错误一律标成拨号错误，`IsWriteResultUnknown` 才知道语句没有发出去；`completeMySQLDSN`：给 MySQL 加 `interpolateParams=true` 并关掉 `PrepareStmt`，改回去会让一条断掉的连接卡住所有相同的查询）、`model/log_index.go`、`service/log_index_cli.go`（`main.go` 里的 `log-index` 命令）、`model/log_hours.go`（表 `log_hours`，`model/main.go` 的两处迁移列表；任务 `log_hours` 在 `model/system_task.go`、`controller/system_task_handlers.go`、`web/src/features/system-info/constants.ts`），以及 `model/log.go`（`logUserId`、`selectLogs`、`LogFilter.userIndexHint`：让 MySQL 只用 `idx_logs_user_usage`，丢了没有测试会发现，只是按密钥等筛选的统计又变慢；`logPageColumns`、`logPageDB`、`logPageError`、`ErrLogSearchTooLong`：日志页面的查询最多 30 秒；`SumUsedQuota` 没有筛选条件时调用 `sumSiteQuota`；`countUpToCap` 有一个 `hint` 参数，`SumUsedQuota` 多一个 `userId` 参数）、`controller/log.go`（`GetLogsSelfStat`）、`common/log_text.zh-CN.json`；测试 `model/mysql_dial_test.go`、`model/log_index_test.go`、`model/log_hours_test.go`、`controller/log_export_test.go` | 数据库连接丢包时不再干等（第三十九节），日志很多时的三个索引和按账号编号查日志（第四十节） |
| `model/usedata.go`（读 `quota_data` 的函数、`quotaDataDB`、`quotaDataColumns`、`ErrQuotaDataTooLong`）、`model/usedata_flow.go`、`model/usedata_rankings.go`（`GetRankingQuota` 代替上游的 `GetRankingQuotaTotals` / `GetRankingQuotaBuckets`）、新文件 `service/usage_pages.go`、`controller/usedata.go`、`controller/rankings.go`、`main.go`（`WarmModelSquareOrder`）、`model/log_index.go`（表 `quota_data` 的两个索引）、`model/log.go`（`findLogPage`、`pageIndex`、`streamLogs`）、`model/audit_log.go`（`GetAuditLogs` 多返回一个 `totalCapped`）、`model/{task,midjourney}.go`（列表和计数返回错误，`FillTaskUsernames`）、`controller/{task,midjourney,ratio_sync,perf_metrics}.go`、`pkg/perf_metrics/{metrics,summary_cache}.go`（`QueryDashboardSummary`）、前端 `features/dashboard/{types.ts,lib/{charts,flow}.ts}`（带 `others` 的行）和 `features/usage-logs/audit/`；测试 `model/log_page_test.go`、`model/usedata_flow_test.go`、`service/{rankings_cache,model_square_usage_cache}_test.go`、`controller/{usedata_flow,task_generic,ratio_sync}_test.go` | 见第四十六节。上游改这些查询时：`GROUP BY` 的列要保持索引里的顺序（先 `created_at` 再 `model_name`；先 `user_id` 再 `created_at`），顺序反了结果一样，但慢十倍；读 `quota_data` 一律经过 `quotaDataDB` 和 `quotaDataColumns`，超时用 400 回答；日志列表和导出只在一个索引就能答出编号时（`pageIndex`：一个用户，或只按类型和时间）先查编号再取整行，其他筛选必须直接读整行：只查编号时，MySQL 8.0 会从全站最新的日志翻起，不从时间范围的末尾翻起，导出每一页都重翻一遍；排序都是 `created_at DESC, id DESC` |
| `model/{redemption,topup,user}.go`（`GetAllRedemptions`、`SearchRedemptions`、`GetUserTopUps`、`GetAllTopUps`、`SearchAllTopUps`、`SearchUserTopUps`、`GetAllUsers`、`SearchUsers`）、`model/main.go`（`configureConnectionPool`） | 只读的列表不再开事务：开始、提交和重新准备语句要多跑 4 到 7 个来回，数据库离得远时每次多等 0.1 秒以上。上游改这几个函数时保留不开事务的写法。连接池见第三十九节 |
| 新文件 `model/schema_check.go`（`schema_checks` 表、`checkSchema`、`autoMigrateTables`；`migrateBesideOtherNodes`：别的服务器同时在改表时再试，主库和单独的日志库都用），以及 `model/main.go`（`migrateDB` 拆成 `migrateTables`：只在表结构可能变了时跑，和每次都跑的补数据；`mainTables` 是全部的表）、`model/migration_dialector.go`（数据库名只问一次；读列的时候别的服务器正好加了一列，也不会崩溃）、`service/authz/{seed,enforcer,adapter}.go`、`service/system_task.go`（`keepSystemTaskLease`、清理日志；启动和停止用上游 1.0 的 `systemTaskRunner`、`StopSystemTaskRunner`：`main.go` 收到停止信号时马上调用，所有后台任务都结束并交还租约，所以每个任务的 `Run` 都必须在 ctx 结束时尽快返回）、`service/node_sync.go`、`controller/channel-test.go`（`channelTestTimeout`）、`controller/misc.go`（`statusPayload`）；测试 `model/schema_check_test.go` 等 | 重启和后台任务（见第四十七节）。上游新增的表加进 `mainTables`，**改表结构的步骤放进 `migrateTables`**，每次启动都要跑的才放 `migrateDB`；放改表步骤的新文件名要加进 `schema_check.go` 开头的 `go:embed`，否则改了步骤却不会重新检查。上游改 `migrateDB` 里的 `AutoMigrate` 时，注意不要把两处合成一处 |
| 新文件 `model/log_search.go`（网页查日志：`SearchLogs`、`CountLogs`、`SumLogs`，`logWalk` 一段一段往前查，`logGate` 限制同时查的个数）、`model/log_index.go`（`largeIndexes` 里 `replaces` 不为 0 的几个是重建的，`usableLogIndexes` 看哪些建好了）、`model/log.go`（`Log` 的索引标签：名字和上游一样，列更多；`pageIndex`、`findLogPage`、`SumUsedQuota`）、`model/log_hours.go`（表 `log_hour_usages`，`model/main.go` 的两处迁移列表）、`model/{task,midjourney}.go`（`countTasks`、`newestTasksFirst`）、`controller/log.go`（`answerLogSearch`、`answerLogSum`、`limitLogTimeRange` 多留一小时）、`controller/{task,midjourney}.go`（`taskPage`），前端 `web/src/features/usage-logs/{hooks/use-log-search.ts,components/log-search-progress.tsx,components/common-logs-stats.tsx,components/usage-logs-table.tsx,lib/utils.ts,api.ts,types.ts}`、`web/src/components/data-table/`（`hasNextPage`、`totalCountPending`）、`web/src/lib/http-client.ts`（调用方取消时两次请求都取消） | 列表先出来、总数后数，查不完时说明查到哪里、接着查。上游改 `Log` 的索引标签时保留定制的列，**不要改索引的名字**：名字变了，更新后第一次启动会在日志很多的表上重新建索引，启动要等很久；上游改列表的查询条件时，`LogFilter.apply` 和 `searchIndexes` 一起改；测试 `model/log_search_test.go`、`web/src/features/usage-logs/components/__tests__/log-search.test.tsx`。见第四十八节 |
| 新文件 `web/src/features/model-pricing/{batch-pricing,price-table,pricing-reload,use-pricing-currency}.ts`、`web/src/features/system-settings/models/{batch-pricing-dialog,batch-pricing-summary,price-table-dialog}.tsx`、`use-batch-pricing-context.ts`（同一目录），以及 `web/src/features/model-pricing/pricing.ts`（`applyModelPrices`：很多模型一起改时每张价格表只读写一次）、`pricing-amount-input.tsx`、`web/src/features/system-settings/models/`（`model-ratio-visual-editor.tsx` 的勾选、供应商筛选和两个按钮，`model-ratio-form.tsx` 和 `ratio-settings-card.tsx` 的「恢复上次保存前的价格」、保存失败后重新加载时保留未保存的修改（`pricing-reload.ts` 的 `carryPriceDraft`）、离开页面前的提醒，`price-change-diff.tsx` 的分页，`upstream-price-adjustment.ts` 的 `mapSyncPriceAmounts`）、`web/src/components/data-table/toolbar/bulk-actions.tsx`（`selectedCount`、`selectionNote`）、`web/src/features/model-pricing/currency.ts`（换算成站点货币时去掉小数尾巴）。`batch-pricing.ts` 里的 `sharedPriceName` 照抄后端 `FormatMatchingModelName` 的规则，上游改了那个函数时要一起改；测试 `web/src/features/model-pricing/__tests__/{batch-pricing,price-table,pricing-reload,currency}.test.ts`、`web/src/features/system-settings/models/__tests__/batch-pricing.test.tsx`，`pkg/billingexpr/testdata/frontend_simulation.json` 里 `batch:` 开头的样例（前端和 Go 计费引擎共用） | 模型定价的批量改价、粘贴价格表和撤销（见第四十一节）。只写进页面上未保存的修改，保存仍走原来的确认列表和 `/api/option/model_pricing`（1.0 起网页发 POST，PATCH 留给脚本，两者一样）；保存后的新价格和「恢复」要用的旧价格都来自这个请求的回答（第四十三节），按钮不等列表；别人改过的价格随后由后台重读的列表带来（`ratio-settings-card.tsx` 的 `adoptPricing`）。只打开看过的模型不会一起保存（`model-ratio-visual-editor.tsx` 的 `isOnlyViewed`） |
| 新文件 `model/option_save.go`（设置怎么写进数据库、怎么在本机生效；用的 `model/save_retry.go` 和渠道是同一份，见第四十二节那一行），以及 `model/model_pricing_config.go`（`SaveModelPricing`、`CheckModelPricing`、`storedModelPricing`、`applyModelPricingOption`）、`model/pricing.go`（`pricingList` 是从数据库读的部分，`price()` 套上价格）、`model/option.go`（`ValidateOptions`、`validateOptionShape`、`publishOptions`）、`model/passkey_option.go`（网站地址和 Passkey 域名也用 `runSave` 保存）、`model/{system_sync_task,audit_log}.go`（`BumpSyncTopic` 和 `RecordAuditLog` 最多等 15 秒）、`model/model_pricing_conversion.go`（`conversionRouting`，预览带回现在的价格、保存时核对版本）、`service/node_sync.go`（`RepeatOvertakenSyncTasks`）、`controller/option.go`（`checkOptionUpdate`、`saveOptionUpdates`）、`controller/model_pricing_config.go`、`setting/operation_setting/payment_setting.go`（`ValidateEpaySignOptions`）、`web/src/features/model-pricing/{api.ts,pricing-alerts.tsx}`（`requireStored`、`lookUpSave`：没收到回答时问服务器存了没有；`mergeModelPricing`：用回答更新页面；`FailedSaveAlert`：没保存上时列出每个模型）、`web/src/features/system-settings/models/ratio-settings-card.tsx`（`takeOverSave`：保存、重置、转换之后都走这里；`reloadPricing`：没有回答的保存一直问到有结果为止，中间又保存成功了别的价格也一样）、`web/src/lib/server-error-message.ts`（`isAnswerMissing`）、`web/src/lib/http-client.ts`（合并相同的读取时，`URLSearchParams` 参数不同的不能当成相同）、`web/src/features/system-settings/hooks/use-update-option.ts` 和各设置表单；测试 `model/option_save_test.go`、`controller/{model_management,option_access}_test.go`、`service/node_sync_test.go`、`web/src/features/model-pricing/__tests__/save-errors.test.tsx` | 保存模型价格和系统设置又快又不说谎（第四十三节）。上游改 `mutateModelPricingOptions`、`UpdateOption`、`updatePricing` 时保留：只写改动的行、同步任务在同一个事务里（只改一项时也要用事务，否则放弃了的写入晚到时会盖掉新的值）、先存数据库再改内存、一张表单一个请求。上游在 `updatePricing` 里新增的、来自数据库的内容放进 `pricingList`，和价格有关的放进 `price()`。渠道绑定（1.0 的 `currentPricingScopes`）要在写入价格之前取好，存上以后不能再因为读绑定失败而报错。网页的 `saveModelPricing` 1.0 起发 POST，保留超时、没有回应时去查、`UnansweredSaveError`；`mergeModelPricing` 要保留没有价格但有渠道的任务模型；`model-pricing-sheet.tsx` 的 `commitDraft` 里，上游的 `needsOrdinaryRate` 和定制的 `hasInvalidInput`、`legacyPricesNeedConversion` 都要在。新的设置项如果检查时要看别的设置，用 `checkOptionUpdate` 里的 `current`，不要直接读内存。网页的 `SAVE_TIMEOUT_MS` 要比服务器的 `modelPricingSaveLimit` 长，否则「没有保存」可能是错的 |
| 新文件 `model/write_outcome.go`（`transact`、`RepeatFailedWrite`、`IsWriteResultUnknown`）和测试 `model/write_outcome_test.go`，以及 `model/topup.go`（`settleTopUpOrder`、`PaymentOrderRefused`；`GetTopUpByTradeNo` 多返回一个错误）、`controller/topup_{stripe,creem,waffo,waffo_pancake}.go`、`controller/subscription_payment_epay.go`、`service/waffo_pancake.go`（付款回调）、`model/subscription.go`（`RefundSubscriptionPreConsume` 和它用的 `postConsumeUserSubscriptionDeltaTx`）、`service/{billing,billing_session,funding_source,quota,text_quota,violation_fee}.go`（`SettleRequest`）、`model/task.go`（`ReturnQuota`、`RefundAll`、`FinishRefund`、`RefundDue`、`GetTasksWithRefundDue`、`AwaitInsertResult`，去掉了 `TaskBulkUpdateByID`）、测试用的 `internal/dbfault/dbfault.go`、`service/{task_billing,task_polling}.go`、`model/midjourney.go`（`FailWithRefund`：标记失败和退款是一个事务；`UpdateWithStatus` 不写计费的三列）、`service/midjourney.go`（`InsertMidjourneyTask`；`FailMidjourneyTask` 代替 `RefundMidjourneyQuota`）、`relay/mjproxy_handler.go`、`controller/midjourney.go`、`relay/channel/openai/relay_image.go`（写给用户失败时不减少张数）、`relay/channel/task/jsplugin/adaptor.go`（`service.DoTaskPollRequest`）、`controller/relay.go`（任务提交后的结算）、`model/redemption.go`（`CreateRedemptions`）、`common/email.go`、`model/user.go`（`NewAffCode`、`ExplainTakenAccountValue`）、`controller/user_quota.go`（`writeMoneyActionError`）、`relay/channel/openai/relay_realtime.go`（`realtimeMeter`）、`relay/websocket.go`、`service/quota.go`（`PreWssConsumeQuota`、`PostWssConsumeQuota`、`realtimeSessionQuota`）和测试 `controller/realtime_billing_test.go` | 见第四十五节。合并时注意：实时语音整份用定制的 `realtimeMeter`、`realtimeSessionQuota`、`BoundRealtimeUsage`，上游 1.0 的 `realtimeUsageTracker`、`RealtimeChargedQuota` 解决的是同一件事，不要合进来，否则又会扣两次；`PreWssConsumeQuota` 只能把预扣补到会话到现在的费用；改余额、订阅、任务额度的写入，只有一条语句的也一样，用 `repeatTransaction` 或 `transact`（只有它们分得清提交前后断开；批量更新为了快不开事务，结果不明时只记日志），数据库错误的判断只写在 `model/write_outcome.go` 一处，只有确定没写入的错误才能重试，**不要给它们加普通的重试**；付款回调里读订单出错不能当成「订单不存在」，用会返回错误的 `GetTopUpByTradeNo` 和 `FindSubscriptionOrder`，不要换回上游的 `FindTopUpByTradeNo`、`FindSubscriptionOrderByTradeNo`；`PaymentOrderRefused` 要先判断 `IsDatabaseFailure`；上游新加的结算路径用 `SettleRequest` 而不是只记一行日志（1.0 的 `settleUsageQuota` 只负责判断「无输出失败不扣费」，再调用它）；任务失败要经过 `UpdateWithStatus`（它写退款标记，不写额度），退款要经过 `RefundAll` 或 `ReturnQuota`；轮询上游的请求要经过 `DoTaskPollRequest` |
| `web/src/i18n/locales/*.json`、`web/src/i18n/static-keys.ts` | 充值活动的 96 条文案（界面 76 条，后端控制台消息 20 条：保存校验和充值日志里的活动说明） |
| 新文件 `web/src/features/users/components/dialogs/user-email-dialog.tsx` 和它的测试，以及 `controller/user.go`（`AdminUpdateUserEmail`、`replaceUserEmail`；`AdminClearUserBinding` 解绑邮箱也走它）、`model/user.go`（`ReplaceUserEmail`；`UpdateWithTx` 不写 `email`；`ClearBinding` 不管邮箱；没有调用者的 `BindEmailToUser` 已删除）、`service/account_security.go`（管理员改邮箱的提醒用另一句建议）、`model/email_binding.go`（`validateEmailBindingAccountWithTx` 读邮箱时加行锁）、`service/security_verification.go`、`service/access_token_scope.go`、`middleware/access_token_routes.go`、`router/api-router.go`（`admin.user.email.update`、`PUT /api/user/:id/email`）、`controller/audit.go` 和 `usage-logs/lib/format.ts`（`user.email_change`）、`common/str.go`（`MaskEmailMiddle`）、`i18n/keys.go` 与三个 yaml（`email.security_event.email_{changed,removed}_by_admin`）、`users-mutate-drawer.tsx`、`user-binding-dialog.tsx`（解绑邮箱的确认文字）；测试 `controller/admin_user_verification_test.go` 的 `TestAdminUpdateUserEmail*` 和 `TestAdminUnbindingAnEmail*`（默认用 SQLite；设 `TEST_SECURITY_DIALECT=mysql` 或 `postgres`，加上 `TEST_MYSQL_DSN` / `TEST_POSTGRES_DSN`，在 MySQL、PostgreSQL 上跑。行锁只有在 MySQL 上才测得出来） | 管理员在编辑用户里更改或移除用户的邮箱（见第十九节）。上游的邮箱一栏是只读的。合并时注意：把整个用户写回数据库的地方（禁用、改角色等走 `UpdateWithTx`）不能带上 `email`，否则同时进行的操作会把旧邮箱写回来；要写邮箱就用自己的 `UPDATE` 并先取 `lockNormalizedEmail` |
| 新文件 `model/user_ip.go`（表 `user_ip_usages`、内存里的计数 `userIpCounter`、`RequestIP`、`IPNetwork`、`logAddress`）、`model/user_ip_report.go`、`controller/user_ip.go`、`common/cloudflare.go`（Cloudflare 公布的地址段），以及 `model/log_other.go`（`Log.format`：所有返回日志的地方都经过它，网站记的 IP 在这里去掉；`logOtherVisibilityOps`；标记 `root_info.site_ip`）、`model/log.go`（`AdminLogFormat`、`LogFilter.Ip`；三种日志用 `logAddress` 写 `Ip`；`RecordConsumeLog` 里在判断 `LogConsumeEnabled` 之前计入花费；`StreamAllLogs`、`SumUsedQuota` 的参数）、`model/log_moderation.go`、`model/log_search.go`（`rareIndex` 先看 `idx_logs_ip`，`longerThan` 决定用它还是按时间往前找）、`model/log_hours.go`、`model/shutdown_save.go`、`model/main.go`（`mainTables`）、`model/option.go`、`controller/log.go`（`allLogsFilter`、`allLogsFormat`）、`controller/option.go`（`optionAreaUserIp`）、`middleware/auth.go`（`RootAuth` 重新加回来，只给这两个接口用；`TokenAuth` 里的 `countApiCall`）、`router/{api,relay}-router.go`、`middleware/access_token_routes.go`、`main.go`（`StartUserIpSaving`、`log-ip-clear` 命令）、`service/log_index_cli.go`（`RunLogIpClearCLI`）、`controller/channel-test.go`（渠道测试没有来源 IP，不记） | 记录每个用户从哪些 IP 调用，只有 root 能看到（见第四十九节）。合并上游时：上游新加的、会返回 `model.Log` 的接口，必须先经过 `FormatRootLogs`、`AdminLogFormat`、`formatUserLogs` 之一（上游 1.0 的 `formatForViewer` 已并进 `Log.format`，上游再改日志的显示规则时改这里），`FormatRootLogs` 只能给 root；上游新加的写日志的函数如果填 `Ip`，要改用 `logAddress`；上游新加的、不经过 `TokenAuth` 的调用入口要加 `middleware.CountApiCall()`。`router` 包的 `TestUserIpsAreForRootOnly` 会把每条路都走一遍 |
| `web/src/features/users/components/dialogs/{user-ips,ip-users}-dialog.tsx`、`call-ip-list.tsx`、`lazy-user-ips-dialog.tsx`、`web/src/features/users/lib/call-ips.ts`，以及 `web/src/features/usage-logs/`（列表、详情、筛选里的 IP）、`web/src/features/system-settings/maintenance/user-ip-record-fields.tsx`、`web/src/features/security/components/privacy-card.tsx` | 「调用 IP」窗口、使用日志里的 IP 和设置，都只对 root 显示（见第四十九节） |
| `constant/channel.go`、`common/api_type.go`、`web/src/features/channels/{constants.ts,lib/channel-utils.ts}` | **NovelAI 固定是 64，OpenCode 固定是 65**（上游的 OpenCode 是 64）。两个编号都已经存进数据库，以后不能改；上游再加新的渠道类型时从 66 起排，前后端一致。`ChannelBaseURLs` 按编号做下标，中间不能空。`TestNovelAIChannelRegistration`、`TestOpenCodeChannelRegistration` 会检查 |
| `controller/topup_stripe.go`（`stripeSessionTradeNo`、`createStripeCheckoutSession`、`invoicePaid`、`closeStripeOrder`、`paymentCallbackStatus`） | 上游 1.0 的订单号由付款会话算出（`stripe_` 开头），不再认请求里带的订单号。`stripeSessionTradeNo` 是定制的例外：更新前开的 `ref_`、`sub_ref_` 订单和老套餐的续费靠它，只在不是付款链接、且和订单创建时间相差 300 秒以内时才认。订阅模式不传 `customer_creation`。回调出错返回 503 |
| `model/database_error.go`、`common/message.go`（`PublicError`）、`model/main.go`（四种数据库都经过上游的 `openDatabase`，PostgreSQL 仍用 `openPostgres` 的连接池，MySQL 仍用 `mysqlConnector`、`completeMySQLDSN`） | 上游 1.0 不再把数据库和网络错误的原文给网页。`databaseError` 不能包着 `*common.Message`，给用户看的文字由 `PublicMessage()` 交出：定制代码用「错误里有没有 Message」判断是不是拒绝，包着的话，数据库断线会被当成拒绝，付款通知就不会再发。带 `{{error}}` 的提示要单独对 error 参数调用 `common.PublicError`，否则整句会被换掉（`controller/login_email.go`） |
| `router/api-router.go`（`registerDashboardWrite`、`handlePermissionWrite`、`handlePermissionRoutes` 的 `postPath`）、`middleware/access_token_routes.go`（`DeclareDashboardPostAlias`）、`router/channel-router.go`，前端 `features/{model-audit,request-details}/api.ts`、`features/channels/lib/confirm-save.ts` | 控制台不再发 PATCH、DELETE，每个这样的接口都有一个 POST 地址，权限、令牌范围和审计与原来的一样。定制版的权限路由在路由表里写 `postPath`；以后新增删除、修改接口时同样加上，前端用 POST。`TestDashboardPOSTAliases`、`TestRechargeRoutesRefuseDeputyAdmins`、`TestPricingWritesAndLogCleanupNeedBillingWrite` 会检查 |
| `model/twofa.go`、`service/security_verification.go`（`ErrVerificationCodeSpent`）、`controller/login_verification.go`、`middleware/{rate-limit,utils}.go`、`web/src/features/auth/` | 两步验证码只能用一次（上游），重复提交用过的正确验证码不计入登录锁定（定制）。限流没有采用上游的 499：定制版用 `WithoutCancel` 照常计数。两个 abort 函数都先经过 `respondNovelAIError`，`/ai/` 路由保持 NovelAI 的错误格式。登录、注册、找回密码页面先校验图形验证码，再用上游的 `consumeTurnstileToken` |
| `relay/channel/claude/{relay-claude,relay_responses}.go`、`relay/channel/aws/relay-aws.go` | 用上游 1.0 的 `Stream` 结构，收尾前都要先调用 `ReportStreamInterruption`；`stopStream` 把客户端离开记成 client_gone，不算失败 |
| `relay/channel/gemini/relay-gemini.go`（`GeminiChatStreamHandler`、`GeminiImageHandler`）、`relaykit/relayconvert/internal/gemini_chat/to_oai_chat_resp.go`（`GeminiToChatStreamState`）、`relay/channel/jimeng/image.go`、`relaykit/relayconvert/reasoning/gemini.go` | 上游在第一个结束原因之后丢掉正文，定制版照常转发，最后再发一次结束块；流被切断时不补 stop。张数只用 `DeliveredImageCount` 算一次，不要把上游另外的计数加回来。`geminiLevelForEffort` 里上游的 helium 分支和定制的 3.7 / 3.8-flash 规则都要有 |
| `controller/model.go`（`modelListPolicy.allows`）、`controller/plugin_read.go`、`router/plugin-router.go` | 用户禁止使用的模型在 `modelListPolicy.allows` 里判断，`/v1/models` 和插件的模型列表都经过它；用户有禁止的模型时，插件不能替他读上游资源（403）。插件的只读路由也挂 `NoSharedCache`，不挂 `TokenRateLimit` |
| `web/src/features/channels/lib/channel-form.ts`、`web/src/features/keys/components/api-keys-mutate-drawer.tsx`、`web/src/features/pricing/{index.tsx,lib/model-family.ts,components/model-family-price.tsx,components/pricing-family-cells.tsx}` | 渠道表单用上游的 `channelFormShape`、`validateChannelFormRules`、`routingFormSchema`，定制的字段和长度检查放在里面。令牌的分组选项是「跟随用户」、可用分组、锁定分组，三样都要有。系列卡片上游没有：上游改 `withBasePricing`、`getDynamicPricingSummary`、`getSortPrice` 的参数时，这几处要跟着传分组，倍率只能乘一次 |
| `go.mod`、`relaykit/go.mod` | 取高版本；定制版直接依赖 `golang.org/x/mod`、`github.com/rivo/uniseg`、`github.com/ClickHouse/ch-go`，relaykit 直接依赖 `golang.org/x/text`。用 `go mod tidy -diff` 检查 |

rc.30 → rc.40 这次合并的经验：上游把重试判断从 `controller/relay.go` 挪到了 `service/relay_error.go`，重构了 `web/src/lib/http-client.ts` 和登录跳转 hook，`main.tsx` 里 `i18next` 的导入被上游删掉了（我们的 `ensureLocale(i18next.language)` 还要用，合并后要补回来）。解冲突时以上游为主体，把上表里的定制点重新加回去。

rc.40 → rc.41、rc.41 → upstream main（1a4166d8e）都是无冲突合并，上表定制点全部原样保留。

rc.41 → rc.42（2026-10-08）：上游自己也修了「前端静态文件把页面限流用光」——静态文件改为预压缩直出，并单独加了一个默认关闭的静态限流（`GLOBAL_STATIC_RATE_LIMIT_ENABLE` / `GLOBAL_STATIC_RATE_LIMIT` / `GLOBAL_STATIC_RATE_LIMIT_DURATION`）。冲突在 `router/web-router.go`、`middleware/rate-limit.go`：以上游结构为主，保留我们的缺失 chunk 404、Redis 故障放行，并在预压缩路径补上 `If-None-Match` → 304（上游这条路径不回 304，会让浏览器每次重新下载整个 chunk）。另外上游把 Go 升到 1.26、构建时用了 moejs 的 PGO 文件，Dockerfile 已同步，不需要手动处理。

注意 rc.41 → upstream main（1a4166d8e）那次合并的 7 个提交里有一条（feefe09f2）：Waffo Pancake 的支付回调现在会校验 Store ID，后台「Waffo Pancake」设置里的 Store ID 必须已填写且和商户后台一致，否则订单回调会被拒绝、充值不到账。

rc.42 → rc.46、rc.46 → rc.49 两次的冲突和处理写在合并提交 `f2184ca4d`、`11a3b1251` 的提交信息里（`git show -s <提交>`）。

rc.49 → rc.51（2026-11-25，合并提交 `4cdc46af5`）：上游这一版的主体是 provider 插件、请求处理插件和社区插件市场（#8271）。57 个文件冲突（后端 38、前端 19），绝大多数是两边在同一位置各加了一段，两边都保留：
- 中继入口（`controller/relay.go`、`controller/plugin_protocol*.go`、`middleware/task_plugin.go`、`relay/responses_websocket.go`、`relay/relay_task.go`、`relay/{claude,gemini,image}_handler.go`、`relay/responses_request.go`、`relay/chat_completions_via_responses.go`）：上游请求插件的各个阶段和我们的外部审查、`safety_identifier`、保活、上游余额错误屏蔽并存。顺序是：全局实例和请求所在分组的实例的插件 ingress（可改写请求体）→ 解析 → 每次尝试先审查 → 设置 `safety_identifier` → 渠道绑定实例的 ingress（以及自动分组跨分组重试后才生效的分组实例的 ingress）→ 插件 outbound → 参数覆盖 → 插件 egress（Chat Completions 转 Responses 时，渠道绑定实例的 ingress、outbound 和参数覆盖都在设置标识之前，见第十八节限制 12）。审查只看得到请求开始时那次 ingress 的改写，看不到渠道绑定实例的 ingress 和 outbound 的改写（和参数覆盖一样，见第十八节限制 15；视频任务 `/v1/videos` 例外，每次尝试先执行这些 ingress 再审查）；请求处理插件只有 root 能配置。
- 渠道余额：上游把「更新全部渠道余额」改成并发的系统任务，每次查询结果存进 `other_info.balance_detail`。NovelAI 的规则（余额为 0 不自动禁用、币种是 Anlas）挪进了上游的新文件 `controller/channel_balance.go`；渠道类型在 NovelAI 和其他类型之间切换时，`ClearBalance`（现在是 `ForgetBalance`，只改内存里的渠道，和其他改动一起存）连 `balance_detail` 一起清掉。
- `service/relay_error.go` 用上游抽出的 `RecordRelayErrorLog`，上游余额错误屏蔽合在同一个内部函数里；`service/quota.go` 的 `PreWssConsumeQuota` 用上游的新返回值，免费分组照旧不扣费；NovelAI 的 `n_samples` 校验挪到参数覆盖和插件 outbound 都执行完之后，两者任一改了请求体都会再校验。
- NovelAI 原生接口（`/ai/generate-image` 及 `/v1`、流式变体，`relay/novelai_handler.go`）原样转发客户端请求体，请求处理插件按透传渠道执行：每次尝试的 egress 检查原样发出的 JSON（全局实例和渠道绑定的实例都执行，拒绝时不发送、不计费），渠道绑定插件的 ingress 和 outbound 不执行，在日志里记为未检查（`router` 包 `TestNovelAINativeRoutesRunTheRequestPluginEgress` 覆盖）。
- 上游去掉了「敏感词过滤」设置（`CheckSensitive*`、`SensitiveWords` 等）：启动时把原来的敏感词自动搬进一个全局「请求过滤」插件实例，并删除旧设置项；回滚到旧版本后旧的敏感词设置不会回来（旧版本里敏感词检查变成关闭、词表为空）。
- 保活：上游 provider 插件的流式转换器会自己起 ping，请求插件的响应采集和回复检查会包在保活写出器外面，合并后两路心跳会同时写，只发过心跳的失败无法换渠道重试。现在 provider 插件路径装了保活写出器时不再自起 ping，`keepAliveWriterOf` 沿 `Unwrap` 找保活写出器（`router` 包 `TestPluginStreamErrors` 和 `TestChannelReportPluginKeepsKeepAliveRetries` 覆盖）。
- i18n：后端 `i18n/keys.go` 和三个 yaml、前端 7 个语言包都按 key 取并集，合并后 `node scripts/sync-i18n.mjs` 无差异。

下次合并要注意：同步分支经 PR 合入 `main` 时选「Create a merge commit」，不要 Squash，否则丢掉上游父提交，下一次同步会把上游整段历史都当成冲突；上游新增的管理接口要同时出现在 `middleware/access_token_routes.go` 里（`router` 包的 `TestAccessTokenRouteRulesCoverEveryDashboardRoute` 会检查），并确认副管理员拿不到充值数据（第十七节）；上游每多一个能改写请求体的插件阶段，都要确认它在审查之前还是之后（第十八节），以及 NovelAI `n_samples` 这类计费数量在改写之后仍被校验；上游新加的 ping，或新包在 `c.Writer` 外面的 writer，都要确认装了保活写出器时不会再发第二路心跳（writer 要实现 `Unwrap`）；上游新增的、不经过 `DoApiRequest` 自己构建上游请求的代码，都要用 `http.NewRequestWithContext(c.Request.Context(), …)` 绑定客户端的请求，否则客户端断开后上游照样把回答生成完，还可能照常计费（provider 插件路由由 `router` 包 `TestPluginConverterCancelsTheUpstreamWhenTheClientLeaves` 覆盖）。

rc.51 → rc.52（2026-11-28，合并提交 `0ab02e0fc`）：上游这一版有一个找回密码的安全修复，插件 API 拆成了独立的 `pluginkit` 模块，provider 插件路由可以按渠道开关，模型广场加了推荐排序。32 个文件冲突（后端 19、前端 13）：
- 找回密码与登录（`common/verification.go`、`controller/misc.go`、`model/user.go`）：上游的修复（重置令牌和链接都用账号里存的邮箱、邮件发到这个地址、令牌校验时即作废、登录时精确匹配邮箱）和第十九节的验证码、每邮箱限额、审计、登录锁定并存。定制版的登录走 `FindPasswordLoginUser`，上游的精确邮箱查找放进了这里，只改 `ValidateAndFill` 对实际登录不起作用。
- 模型广场：两边都新建了 `setting/operation_setting/model_square_setting.go`，类型、变量、配置名和校验函数都同名，合成一个结构（见上表）。上游新的默认排序「推荐」在没设推荐顺序时和原来的按名称排序一样，系列卡片的排法见第十四节。
- 选渠道：上游重构了 `CacheGetRandomSatisfiedChannel`，模型不在任何可用分组时返回 404、否则 503；定制的已试渠道和渠道限额用完的 429 都保留，429 在上游的判断之前。`ShouldDisableChannel`、`RecordPolicyFailure` 改用上游的 `RelayErrorSource`，NovelAI / Gemini 免费 key 忙碌仍不禁用渠道，客户端断开仍单独归类。
- 任务插件和外部审查：上游 #8335 去掉了「一种内置渠道类型只能由一个插件声明」的限制，Sora 以外的任务插件也能在 OpenAI 渠道上提交任务，而审查只认得 Sora 的请求（`relay/moderation` 的 `CheckTask` 只看 `prompt`）。现在开启审查的 OpenAI 渠道上，其他任务插件的提交一律按「不支持」拒绝（第十八节限制 7）；`relay/relay_task.go` 把执行插件的 key（新文件 `relay/channel/task/jsplugin/plugin_key.go`）传给 `CheckTask`。
- relaykit 的 Gemini 转换：思考和正文照旧分字段，同时用上游的逐字拼接文本和 grounding 偏移（只按正文计算）。
- 上游 #8474 让 Claude 格式的每个事件只以一个空行结尾，定制版的流内错误事件（`WriteStreamError`）跟着变。上游新的 Gemini 音频计费测试假设流里的 `{"error":…}` 被丢掉、照常计费；定制版按上游给的状态码报错（第七节），和 Claude 流内的 `error` 事件一样退还预扣额度，出错前已输出的部分不计费，这个测试改成期望报错。（1.0 起 Claude 和 Gemini 都改为：已经输出过的按输出的部分扣费，一个字都没输出的退还，见第五十二节。）
- i18n：前端 7 个语言包按 key 取并集，没有两边都改过的 key，`node scripts/sync-i18n.mjs` 无差异。

下次合并还要注意：上游再改找回密码或登录时，确认改动落在定制版实际调用的 `FindPasswordLoginUser` 和 `SendPasswordResetEmail` 的分支里，每个请求仍写一条审计、未注册的邮箱仍得到同样的回答；上游的测试连续给同一邮箱发重置邮件时，要在测试里关掉定制的找回密码验证码和每邮箱限额（`controller/email_delivery_test.go` 就是这样做的）；上游给 `model_square_setting.go` 加设置项时，分清它属于显示设置还是排序设置，两者各走各的保存接口；上游改模型广场的排序时，同时看 `lib/model-family.ts` 里系列卡片的排序；定制版或上游新增顶层路由时，同步 `pluginkit/host.go` 的 `newAPIReservedKeys`；上游给 Sora 以外的内置任务插件加上 OpenAI 渠道类型（1）时，开启审查的渠道会拒绝它的任务，要支持就先在 `relay/moderation` 里为它的请求写文字提取。

rc.52 → v1.0.0（2027-01-01）：150 个提交，166 个文件冲突（后端和其他 116、前端 50）。上游这一版修了很多和定制版重复的问题，原则是同一件事只留一套，一般用上游的结构，加上定制版多出的保证：
- 计费和结算：用上游「余额或订阅和令牌在同一个事务里结算」的新文件，保留订阅扣满后转扣余额、赠送额度的记账、断线重试和「结果不明」的处理。实时语音、批量更新的写库、停机等退款仍是定制的那一套；`outage-refund` 等命令不走批量更新。
- 付款：额度、报价、下单用上游的 `creditedQuota`、`topUpQuantity`、`pendingOrder`，外面套着定制的活动、返利和重复回调处理。Stripe 的收款金额 1.0 起由服务器算，所以折扣和永久折扣对 Stripe 也有效。更新前开的 Stripe 订单和老套餐的续费照常认。
- 流式回答：用上游新的采集和转换结构，保留「收到就转发」、截断时报错、拒绝原因、工具计数和余额错误屏蔽。上游中途报错时，Claude、AWS Bedrock 改为按已输出的部分扣费。
- 渠道：保存、缓存和选渠道是定制的，恢复检查、测试和按权限返回渠道配置是上游的。OpenCode 改编号为 65。
- 后台任务和停机：启动、停止用上游的，续租、等请求和保存用量是定制的。
- 数据库错误：上游把原文藏起来，定制版改了包装方式，免得付款通知把断线当成拒绝。
- 登录：上游的后台发信、验证码只能用一次，和定制的验证码、每邮箱限额、审计、锁定并存。
- 模型状态：判定规则是定制的，只补上上游新用到的错误码。
- 前端：7 个语言包按 key 取并集；两边都改过的页面以上游为主体，把定制的字段和检查放进去。

下次合并要注意：上游新的加锁、写库、退款、结算代码，先看定制版是不是已经有同一件事，两套都留就会扣两次或死锁；先看表里带「1.0」的说明；语言包里 `footer.new\u0061pi…` 那个键的转义在这次同步时丢过一次，合并后用 `grep -c 'footer.new\\u0061pi' web/src/i18n/locales/*.json` 确认每个文件都是 1；`web/src/i18n/__tests__/usage-log-headers.test.ts` 直接导入 7 个 JSON（上游从 `config` 导入，定制版的语言包是按需加载的）；上游新加的 `useQuery` 如果只是页面的一部分，要带 `meta: { errorPage: false }`，否则一次 500 会把整页换成错误页；使用日志里上游用 `parseLogOther(log.other)` 的地方改成 `getLogOther(log)`。

和 1.0 同步一起修的问题（第五十二节末尾），改了下面这些地方，合并时保留。上游自己修了同一个问题的，用上游的，但先跑一遍写在后面的测试：
- `setting/config/config.go`（`registeredDefaults`、`updateConfigFromMap` 的 Struct 分支）：结构体设置在注册时的默认值上解码再整体替换，不要改回直接解码到正在用的值；自带 `UnmarshalJSON` 的类型仍由它自己加锁替换。测试 `TestUpdateConfigFromMap_StructReplacement`。
- `setting/rate_limit.go`（`UpdateModelRequestRateLimitGroupByJSONString`）：先解码，再用写锁整体替换，不要改回 `RLock`。
- `setting/ratio_setting/model_ratio.go`（`getHardcodedCompletionModelRatio`）：gpt-3.5 的判断必须在 `gpt-` 分支的默认 2 倍之前，并且返回不锁定。
- `model/usedata.go`（`ModelName` 的 `size:255`，保存间隔限制在 1 到 1440 分钟）、`model/main.go`（`migrateQuotaDataModelNameLength`）、`model/option.go`（`DataExportInterval` 的检查）、`common/log_text.zh-CN.json`：GORM 不会自己加长已有的列，这一步要保留；MySQL 用 `ALGORITHM=INPLACE`，失败只写日志，不影响启动。
- `model/channel.go`（`GetNextEnabledKey`）：没开内存缓存且是轮询模式时，在轮询锁内重新读取渠道，再选密钥、写回下标。
- `model/ability.go`（`GetChannel`）：先去掉额度用完的渠道，再决定要不要按通配名查，和 `GetRandomSatisfiedChannel` 的顺序一致。
- `model/prefill_group.go`（`takeName`）：新建和改名前先清掉同名的已删除行，MySQL 没有部分唯一索引。
- `model/subscription.go`（`advanceSubscriptionPeriod`）：重置时间已过的订阅一定要改写 `next_reset_time`，即使这次不重置，否则重置任务会死循环。
- `controller/payment_webhook_availability.go`（`isCreemWebhookEnabled`）：只看支付合规和回调密钥，不看商品列表，和 Stripe 一样。
- `controller/channel.go`（AddChannel 循环里复制结构体；validateChannel 和 EditTagChannels 调用 `relaycommon.ValidateParamOverride`）：上游改添加渠道或校验时保留这三处
- `controller/channel-billing.go`（GetResponseBody 拿到响应后立即 defer 关闭）、`controller/uptime_kuma.go`（取心跳列表最后一条）：上游若自己修了，用上游的
- `controller/model.go`：ListModels 的筛选抽成 `listedModelNames`，RetrieveModel 与它共用并返回 404；上游改模型列表的筛选规则时要改到 `listedModelNames` 里
- `service/file_service.go`：base64 缓存键是整段内容的 SHA-256，不要退回「长度 + 前 128 个字符」
- `service/channel_select.go`（`randomChannelWithKey`、`passOverKeylessChannel`，以及指定渠道和亲和两处判断）、`dto/channel_constraints.go`（`FilterExcludedChannel`、`ExcludedChannelID`）、`model/channel_constraint.go`：密钥全部禁用的渠道在选渠道时跳过并重新停用；上游新增选渠道的入口时要走 `CacheGetRandomSatisfiedChannel` 或 `SelectChannelForRequest`
- `relay/common/override.go`：上游的 `tryParseOperations` 换成返回错误的 `parseOperations`，新增 `ValidateParamOverride`（保存时检查）；运行时读不懂的规则不生效、写一行日志，不把 `operations` 发给上游
- 新文件 `model/registration_code.go`，以及 `model/auth_flow.go`（用途 `registration`）、`controller/misc.go`、`controller/user.go`（Register）：注册邮箱验证码存 `auth_flows` 表。`common/verification.go` 只留 `GenerateVerificationCode` 和 `VerificationValidMinutes`，内存版的 RegisterVerificationCodeWithKey、VerifyCodeWithKey、ConsumeCodeWithKey、DeleteKey 已删除；上游代码或测试再用到它们会编译失败，改用 `SaveRegistrationCode`、`CheckRegistrationCode`、`ConsumeRegistrationCode`。
- `controller/user.go`（UpdateSelf）：改密码后先推进当前会话，再发通知邮件
- `service/auth_session.go`（RefreshLoginSession）：版本不一致时先从数据库重读会话、再重读用户，仍不一致才吊销；`docs/authentication.md` 多节点表格补了半句
- `service/fingerprint/console_reads.go`（BulkAddTargets）、`model/write_outcome.go`（`IsUniqueConflict`）：只有唯一键冲突才算已存在
- `common/log_text.zh-CN.json` 新增两行日志译文；七个前端语言文件新增 `Invalid parameter override: {{error}}`
- `relay/channel/cohere/relay-cohere.go`：`requestOpenAI2Cohere` 先找最后一条用户消息作 `message`，其余按原顺序进 `chat_history`；`cohereStreamHandler` 的读取任务要保留 `ctx`/`cancel`、`select` 发送和容量为 1 的 `stopChan`
- `relay/channel/zhipu/relay-zhipu.go`（`zhipuStreamHandler`）、`relay/channel/xunfei/relay-xunfei.go`（`xunfeiMakeRequest(ctx, …)`、两个 handler 里的 `cancel`、`context.AfterFunc` 关闭 WebSocket、发送首个请求失败时关闭连接）：读取任务随处理函数结束；讯飞的 ctx 故意不跟随客户端请求，免得丢掉最后一帧的用量
- `relay/channel/tencent/adaptor.go`、`relay-tencent.go`：签名在 `DoRequest` 里按最终请求体计算（`getTencentSign` 的第一个参数是请求体字节），`SetupRequestHeader` 固定 `Content-Type: application/json`；上游若仍在 `ConvertOpenAIRequest` 里签名，保留本仓库的
- `relaykit/relayconvert/internal/oai_chat/to_gemini_chat_req.go`：Markdown 图片循环结束后追加剩余的 `text`；图片起点用 `strings.LastIndex` 取最近的 `![`
- `relaykit/types/error.go`（`ToClaudeError`）：`Code` 为 nil 或空时用 `openAIError.Type`
- `relaykit/dto/openai_request.go`（`parseContent`）：`video_url` 同时接受字符串和 `{"url": …}` 对象
- `relaykit/relayconvert/internal/toolconv/decode.go`：`geminiToolFieldNames`、`geminiToolJSONNames`，`decodeGeminiDefinitions` 读取工具和每个函数声明之前都要调用
- `relaykit/relayconvert/internal/oai_chat/to_oai_responses_stream_resp.go`：`tools` 列表、`toolsByIndex` 只记当前继续哪个调用、`chatToResponsesOutputRef.Tool`；没有 index 时按位置编号，同一 index 出现新 id 时的判断在 `appendToolCallDelta` 开头
- 新测试文件 `relay/channel/cohere/relay_cohere_test.go`、`relay/channel/xunfei/relay_xunfei_test.go`；扩展了 `relay/channel_client_gone_test.go`、`relay/channel/tencent/dispatch_test.go`、`relaykit/types/error_test.go`、`relaykit/relayconvert/request_registry_test.go`、`relaykit/relayconvert/internal/oai_chat/to_oai_responses_resp_test.go`
- `relay/relay_task.go`（`tryRealtimeFetch`、`realtimeFetchResponse`）：已结束的任务不再请求上游，非 2xx 的回答不改任务状态；上游恢复旧写法时要保留。
- `relay/relay_task.go`（`ResolveOriginTask`、`remixPricing`、`RelayTaskSubmit` 开头换密钥的几行）、`relay/common/relay_info.go`（`OriginTaskKey`、`RemixUsage`、`RemixRatios`；`OriginTaskID` 现在是上游的编号）、`relay/common/relay_utils.go` 和 `relay/channel/task/jsplugin/adaptor.go`（remix 只留提示词、不改掉 action）、`middleware/distributor.go`（remix 用原任务的模型）、`controller/relay.go`（remix 的回答格式）、`model/task.go`（`OriginModelName`）、`router/video-router.go`：上游自己修好 remix 时，核对计费、密钥、分组和模型限制是否都还在，测试 `router/video_remix_test.go`。
- `relay/relay_task.go`（`RelayTaskSubmit` 第 11 步）：`TaskPricePatches` 里的模型不调用 `AdjustBillingOnSubmit`。
- `router/task-router.go`：提交路由上的 `ModelRequestRateLimit`（`Distribute` 之前）和 `PerModelRequestRateLimit`（`Distribute` 之后）。
- `model/midjourney.go`（新列 `channel_key`，`json:"-"`）、`model/channel.go`（`KeyForTask`）、`relay/mjproxy_handler.go`（`midjourneyTaskKey`、`useMidjourneyTaskChannel`：地址和密钥必须一起换）、`controller/midjourney.go`（轮询拆成 `pollMidjourneyChannel` 和 `pollMidjourneyTasks`，按密钥查询，查不到且超过一小时的退款）：上游改轮询时，把改动搬到 `pollMidjourneyTasks` 里。
- `service/request_detail_text.go`（`breakLine`、`wrappedBase64Line`）：上游没有这个文件，不会冲突。
- `pluginkit/v1.md`：`originTasks` 一段多了一句，说明多密钥渠道沿用原任务的密钥。
- `web/src/components/ui/combobox-input.tsx`：`getFixedContainingBlock` 要认 `translate`、`scale`、`rotate`（弹窗用的是 Tailwind 4 的 translate，不是 transform）；定位减去弹窗边框、加上滚动距离，列表只放在弹窗内放得下的一侧，`animationend` 时重新测量。测试在 `ui/__tests__/combobox.test.tsx` 末尾。
- `web/src/components/ui/scroll-area.tsx`：Viewport 的 `max-h-[inherit]` 要保留，否则只设最大高度的弹窗又会溢出。
- `web/src/styles/theme.css`、`web/src/styles/theme-presets.css`：保留压深后的 `--success`、`--warning`、`--info`；「Semantic surface bridge」里不要恢复 `--success: var(--chart-2)`、`--warning: var(--chart-4)`、`--info: var(--chart-1)`。上游新增配色后跑 `src/styles/__tests__/status-contrast.test.ts`。
- `web/src/lib/oauth.ts`：Discord 的 scope 保持 `'identify openid'`（空格，不是加号）。
- `web/src/components/json-editor.tsx`：`toggleMode` 切到 JSON 模式时不调用 `onChange`；`parseJsonRows` 遇到不是对象的内容返回 null，并留在 JSON 模式。
- `web/src/components/turnstile.tsx`：上游的 load 监听照用，另外保留脚本 `error` 时删除标签。
- `web/src/components/ai-elements/`：`prompt-input.tsx` 粘贴时有文字就不拦截；`code-block.tsx` 的复制按钮用 `copyToClipboard`；`response.tsx`、`response-renderer.tsx`、`response-renderer-footnotes.tsx`、`response-types.ts` 传递 `footnoteScope`（脚注 id 前缀）。
- `web/src/features/playground/components/input/playground-input.tsx`：`maxFiles={0}` 和 `onError` 提示要保留；词条「The playground cannot send images or files yet」在七个语言文件里。以后支持附件时一起删掉。
- `web/src/hooks/use-table-url-state.ts` 和 `web/src/components/data-table/toolbar/toolbar.tsx`：网址变化时同步 globalFilter，搜索值变了就作废草稿。两处要一起保留，只留一处旧词还会回来。
- `web/src/features/system-settings/maintenance/server-log-files.tsx`、`performance-section.tsx`：两个确认框是受控的，操作开始时关闭。
- web/src/features/channels/components/dialogs/{edit-tag-dialog,tag-batch-edit-dialog}.tsx：models 只在和载入的列表（loadedModels）不同时才提交，不要恢复成「非空就提交」。
- web/src/features/pricing/components/model-details-api.tsx、lib/mock-stats.ts：我们删掉了 RateLimitsSection、buildRateLimits、formatRateLimit 和 RateLimit 类型；上游改动这一段时仍然不要显示编造的数字。
- web/src/features/channels/components/dialogs/param-override-editor-dialog.tsx：保留 normalizeConditions（对象写法的条件）、isVisualOverride（显示不全就用 JSON 模式）、toValueText 和 parseLooseValue 的往返一致（字符串加引号）、自定义错误草稿不 trim、fillTemplate 在 JSON 模式的合并分支。
- web/src/features/channels/components/dialogs/advanced-custom-editor-dialog.tsx：RouteEditor 的 modelsDraft 保存输入中的原文。
- web/src/features/channels/components/dialogs/channel-test-dialog.tsx：askToDeleteFailedModels 在模型全部失败时只提示、不发请求。
- web/src/features/channels/hooks/use-channel-mutate-form.ts（SHARED_UPDATE_FIELDS 里的 settings）和 controller/channel.go 的 UpdateChannel（settingsKept：请求没带 settings 时按已存的设置校验、不写入）必须一起保留；只留前端那一半，高级自定义渠道（类型 58）保存会报 advanced_custom is required。
- controller/channel_upstream_update.go 的 keepUpstreamCheckResults：编辑渠道时保留已存的上游检测时间、待加入和待删除的模型。
- web/src/features/pricing/lib/billing-expr.ts（parseExprLiteral、buildExprLiteral 的引号处理，isCompleteRuleGroup）、web/src/features/system-settings/models/tiered-pricing-editor.tsx（规则组没填完时不提交并标记 data-billing-invalid）、draft-number-input.tsx（onClear）。
- web/src/features/rankings/components/{models-section,market-share-section}.tsx：week 的说明是最近 7 天。
- web/src/features/playground/hooks/use-chat-handler.ts、lib/message/message-streaming-utils.ts：流式片段一律直接拼接；上游的 mergePendingStreamChunk、getAppendableChunk（“以已有内容开头就当成全文”）不要合并回来；测试 hooks/__tests__/use-chat-handler.test.ts。
- web/src/features/wallet/lib/payment.ts（openCheckoutPage）以及 wallet/hooks/{use-payment,use-creem-payment,use-waffo-payment}.ts、subscriptions/components/dialogs/subscription-purchase-dialog.tsx：打开付款页都经过 openCheckoutPage，不要改回直接 window.open。
- web/src/features/wallet/components/subscription-plans-card.tsx：NON_EPAY_TYPES 要包含 stripe、creem、waffo、waffo_pancake；上游加新的独立支付方式时补进去。
- model/token.go（userTokensQuery；GetAllUserTokens 多 status 参数并同时返回总数；SearchUserTokens 多 status 参数）、controller/token.go、web/src/features/keys/{api.ts,types.ts,components/api-keys-table.tsx}：状态筛选在服务端做，表格保留 manualFiltering: true，查询键里要有 statusFilter；测试 TestTokenListsFilterByStatus（三种数据库）。
- web/src/routes/oauth/$provider.tsx：回调参数从 window.location.search 读取，不要改回 useSearch（路由会把纯数字的授权码变成数字）；测试 oauth-callback-mode.test.ts。
- web/src/features/model-audit/components/bulk-target-actions.tsx：批量修改后显示 failed 和 annotation_failed 的窗口；7 个语言包新增 1 条 “Some changes were not completed”。
- web/src/features/system-settings/content/chat-settings-visual-editor.tsx：编辑和删除按原数组下标；测试 content/__tests__/chat-settings-visual-editor.test.tsx。
- controller/custom_oauth.go：UpdateCustomOAuthProviderRequest 的 Scopes、UsernameField、DisplayNameField、EmailField 是指针；测试 TestUpdateCustomOAuthProviderClearsOptionalFields。
- web/src/features/dashboard/lib/charts.ts：createBucketLabeler（按周每 7 天一组）和只补缺口的时间点；processChartData、processUserChartData 都用它；测试 lib/__tests__/charts.test.ts。
- web/src/features/dashboard/components/models/log-stat-cards.tsx：结果经过 requireServerSuccess，失败时调用 handleServerError。
- web/src/features/pricing/components/model-details-api.tsx：Gemini 示例用 x-goog-api-key 和本站地址，rerank 用 buildRerankSample；components/model-details.tsx 的三处分组倍率用 getConfiguredGroupRatio。
- web/src/features/usage-logs/components/usage-logs-mobile-card.tsx：绘图日志卡片取 channel_id 列。
- controller/log.go（canSeeSiteTotals、exportLogs）、controller/channel.go（channelResponse、channelForReader、UpdateChannel 的回答）、controller/channel_quota_limit.go、controller/user.go（adminUserViews 代替 applyAdminUserView）、controller/pricing.go（modelSquareUsage、rankUsage）、controller/channel_inference.go、controller/gemini_free_key_usage.go、controller/performance.go、controller/empty_refund.go、controller/fingerprint.go：用量只在 canSeeSiteTotals 时写进回答，外层指针字段盖住 model.Channel、model.User 里的同名字段；上游新增的返回渠道或用户的接口要经过 channelForReader、adminUserViews。
- model/log_other.go（WithoutUsage、两个键名单）、model/log.go（OneUser）：不带费用的导出。other 只留名单上的键；admin_info 里新增带金额的键要加进 logAdminInfoUsageKeys。
- model/empty_refund.go：EmptyRefundTopUser.UsedBeforeRefunds 现在是 any（里面是 *int64，gorm:"-"），空指针输出 null，没有指针就不输出这个字段。
- web/src/features/usage-logs/lib/export.ts（exportsOneUser、withUsage 参数）、web/src/features/channels（BalanceCell、channel-card、限额窗口、标签行）、web/src/features/users、web/src/features/models 的排序窗口、web/src/features/system-settings 的性能和退款概况：字段没有时不显示，不要改回当作 0。
- `model/user_cache.go`（`syncChargedQuotaCache`）、`common/redis_pause.go`（`RedisPaused`）、`model/quota_settlement.go`：扣费后同步 Redis 里的余额最多等 1 秒，Redis 刚刚没有回应时不等。上游是一直等，Redis 卡住时每个请求都会多等几秒；
- `relay/channel/gemini/relay-gemini.go`（`billFailedGeminiStream`）：流中途报错，有输出的按输出扣费，没有的返回错误；`relay/channel/openai/relay_responses.go`（`MaskResponsesQuotaError`，以及第一个事件就失败、又没有用量时返回错误去重试）；
- `common/model.go`（`IsChatOnlyModel`）、`relay/helper/valid_request.go`（`canEmbed`、`EmbeddingAnswerError`），以及调用它的 `relay/channel/openai/relay-openai.go`（`OpenaiHandler`）和 `relay/channel/gemini/relay-gemini.go`、`relay-gemini-native.go` 的两个向量处理函数：聊天模型收到向量请求时拒绝、不收费（第五十三节）。上游出了新一代聊天模型时，把名字加进 `chatOnlyModels`；
- `middleware/auth.go`（`CallerHas`）、`controller/channel.go`、`controller/channel_upstream_update.go`、`controller/model_meta.go`：处理函数里判断渠道敏感权限时，访问令牌的范围也要有，不要改回 `authz.Can`；
- `model/twofa.go`（`consumeTOTP`）：上一个 30 秒的验证码不接受，也不算猜错；`model/user.go`（`CheckLoginPassword`）：每次登录都做一次 argon2id 和一次 bcrypt 比较。

解冲突的原则：**保留定制改动，接受上游其他部分**。解完必须验证：

```bash
go build ./...
gofmt -l . | grep -v '^web/'
go test ./controller/ -run WaffoPancake        # 手续费换算的断言在这里
cd web && bun install && bun run typecheck && bunx vitest run
```

`.github/workflows/docker-ghcr.yml` 和 `deploy/` 都放在上游没有的路径上，合并时不会冲突。

推上去后自动触发构建：

```bash
git push origin main
```

在 [Actions 页面](https://github.com/ald2015-lr/new-api-custom1/actions) 等构建完成（约 7 分钟），然后在服务器上更新：

```bash
cd deploy
docker compose pull
docker compose up -d
```

上游如果动了数据库 schema，更新前照样先 `mysqldump`。

---

## 四、回滚

### 回滚到上一个定制版本

镜像 tag 是 commit 短 SHA，改 `.env` 一行即可：

```bash
cd deploy
sed -i 's/^NEW_API_TAG=.*/NEW_API_TAG=<上一个短 SHA>/' .env
docker compose up -d
```

历史 tag 在 [Packages 页面](https://github.com/users/ald2015-lr/packages/container/package/new-api-custom1) 能查到。

### 回滚到官方镜像

```bash
cd deploy
docker compose down
docker run -d --name new-api-alpha-us --restart always \
  -p 3009:3000 \
  -v $(pwd)/data:/data -v $(pwd)/logs:/app/logs \
  -e SQL_DSN='<你的 DSN>' \
  -e REDIS_CONN_STRING=redis://redis \
  -e TZ=Asia/Shanghai \
  calciumion/new-api:latest --log-dir /app/logs
```

或者直接把 `docker-compose.yml` 里的 `image` 改回 `calciumion/new-api:latest` 再 `docker compose up -d`（Redis 服务还在 compose 里，网络会自动接上）。

回滚的两个注意点：

1. **定制功能会全部失效**——官方镜像结算币种是 USD、最低充值数量读数据库（你后台设过就是那个值）、没有手续费转嫁。已经产生的订单和用户余额不受影响。
2. **从带「限期奖励」的版本（第十六节）回滚再升级回来之前，先关掉还没过期的限期奖励**：旧版本扣费和转移邀请额度时不会记账到限期奖励上，回滚期间用掉的奖励在新版本看来还是「没用过」，再升级后到期时会被当作未使用的部分扣掉（扣到的就是充值的钱）。回滚后、再次升级前执行一次（只是放弃这些奖励的过期，不扣任何额度；`<当前 unix 时间>` 用 `date +%s` 得到）：

   ```sql
   UPDATE bonus_grants SET status = 'expired', deducted_quota = 0, closed_at = <当前 unix 时间> WHERE status = 'active';
   ```

   这些奖励之后就和普通余额一样永不过期。没有回滚过的站点不需要做。
3. **数据库 schema 不会自动回退**。当前定制版基于 `v1.0.0` 正式版，从它退回上一个定制版本前要做的事见第五十二节的「回滚」。rc.41 启动时新建 `user_access_tokens` 表，并在 `options` 表写入一行 `LegacyAccessTokenRetireAt`（见第五节）；rc.40 启动时会做一次 `options` 表主键修复、新建审计日志/账号安全/请求策略等多张表并给若干列改类型；回滚到 rc.40 之前的镜像时这些新表和列会留在库里——通常是加法式变更，旧版本能正常跑；万一起不来，用切换前的 `mysqldump` 恢复。

---

## 五、故障排查

| 现象 | 排查方向 |
|---|---|
| `docker pull` 报 `denied` | GHCR 包被设成私有了，去 Packages 设置改回 Public，或按开头的命令 `docker login` |
| 容器起来就退出 | `docker compose logs new-api`，八成是 `SQL_DSN` 写错或 MySQL 不通 |
| 最低充值数量还是 1 | 数据库 `options` 表里有旧行，用上面那条 SQL 查，`DELETE` 掉再重启，或直接在后台改 |
| 支付金额不对 | 后台看「计价与手续费」四个值；反推公式是 `实付 = (标价 + 固定费) / (1 - 费率)`，50 元档应为 55.78 |
| 更新到 1.0 以后，Stripe 充值提示「拉起支付失败」 | 多半是「支付网关」里的 Stripe 单价和 Stripe 后台的价格不一致，见第五十二节 |
| 前端页面白屏 | 强刷清缓存；仍然白屏看 `docker compose logs`，可能是构建时前端产物没打进去 |
| 用户看到大大的「500」错误页，刷新就好 | 见下一节。那个 500 是前端兜底页的固定文案，不代表后端返回了 500 |
| 升级 rc.41 约 30 天后，调管理接口的脚本报 `legacy access token has been retired` | rc.41 引入新的个人访问令牌（`nap_` 开头，后台左侧「安全」页的「访问令牌」里创建），旧的「系统访问令牌」从 rc.41 第一次启动起 30 天后停用，截止时间记在 `options` 表 `LegacyAccessTokenRetireAt`（服务端管理，后台改不了）。到「安全」→「访问令牌」新建一个换上即可。**只影响调 `/api/...` 管理接口的令牌；用户调模型用的 `sk-` 令牌完全不受影响** |

---

## 六、「500」错误页与首屏慢：定制版做了什么

前端错误页（`web/src/features/errors/general-error.tsx`）对任何没有 HTTP 状态码的错误都打印固定的 `500`。上游有三条路径会走到这里，定制版逐条处理了：

| 根因 | 上游行为 | 定制版行为 |
|---|---|---|
| 静态资源被每 IP 限流（默认 120 次 / 180 秒，JS/CSS 也计数；一次冷加载就要十几个请求；CDN/反代未配 `TRUSTED_PROXIES` 时全站共用一个桶） | 路由 chunk 收到 429 → `ChunkLoadError` → 500 页 | 限流移到静态资源之后，只对页面 HTML 兜底和 404 计数 |
| 发布新版后，旧标签页请求已不存在的 chunk | 返回 `200 text/html` 的 index.html，浏览器把 HTML 当 JS 执行 → 500 页 | 缺失的 `/static/*` 返回 `404 + no-store`；前端识别 chunk 加载失败后**自动整页刷新一次**（sessionStorage 防死循环），刷新失败才显示「页面部分资源加载失败，请刷新」和一个刷新按钮 |
| Redis 抖动 | 限流中间件直接回 500，每个资源请求都变 500 | 页面层限流在 Redis 出错时放行并记日志；API 层和按用户的限流在 Redis 出错时临时改用本机内存计数继续限流（超限照常 429 并带 Retry-After），不再返回 500，日志每个限流器最多 10 秒一条（「限流检查失败，改用内存限流」）；多节点时每个节点各自计数，相当于暂时放宽到节点数倍。`RATE_LIMIT_REDIS_FAILURE=reject` 恢复旧行为（直接返回 500）。限流次数或窗口配成 0 或负数属于配置错误，不按 Redis 故障处理，照旧直接返回 500 |

首屏慢的处理：

- `/static/*` 文件名带内容 hash，现在按 `public, max-age=31536000, immutable` 缓存，并带 ETag，回源验证得到 304 而不是重新下载
- 七种语言包原本全部打进首屏同步 chunk（约 2.5 MB 原始 / 770 KB gzip），现在只内置英文，当前语言按需加载
- 登录态刷新请求加了 30 秒超时，卡住时以临时错误结束而不是让首屏一直等（普通 API 客户端不加，渠道测试等长请求不受影响）
- 每个响应都带 `X-New-Api-Version`；前端发现与自身构建版本不一致时弹一次「有新版本，请刷新」提示，避免用户在旧页面里一路点到已失效的 chunk
- 系统设置的代码不再打进首屏入口：路由守卫和侧栏只用各设置页的分区元数据，设置页本身随各自页面按需下载。所有页面首次打开都要下载的 JS/CSS 从约 812 KB 降到约 292 KB（6 个文件，gzip，不含语言包）
- chunk 加载器和全部 chunk 文件名的对照表单独放在 `runtime.*.js`，构建版本号写进 `index.html` 的 `<meta name="new-api-version">`（`index.html` 不缓存）：发布只改了某个页面的新版本后，老用户只需重新下载约 19 KB 的 runtime 和改动的那个页面（新增了界面文字时还有当前语言的语言包），不再重新下载约 317 KB 的入口文件；改的是各页共用的界面组件或数据表格时，控制台页面另外重新下载一次 `console-kit`（约 141 KB）或 `console-table`（约 28 KB），模型广场、登录页等公开页面重新下载各自带这段代码的页面文件（约 20–80 KB）；登录页和注册页的空闲预取（见下一条）在页面显示之后同样会重新下载改过的 `console-kit` 或 `console-table`（后者只在 `redirect` 指向带数据表格的页面时），例如改了 `components/ui/select.tsx` 的一句文字后，登录页一共重新下载约 0.18 MB、注册页约 0.16 MB。新版本提示照常按这个版本号和服务器的 `X-New-Api-Version` 比较
- 控制台各页共用的界面组件（`components/ui`、@base-ui、表单）和数据表格分别放在 `console-kit`（约 141 KB）和 `console-table`（约 28 KB）两个文件里，第一次打开控制台时下载，之后切换页面主要只下载该页自己的代码；首页和模型广场不下载这两个文件；登录页和注册页在页面显示 2 秒后、浏览器空闲时提前下载登录后要进入的页面的代码（含 `console-kit`，见第二十节第 9 条）。其余低于拆分阈值的公共代码仍会复制进用到它的页面文件。浏览器实测（2 Mbit/s 网络，下面是实际传输的 brotli 字节）：直接打开登录页时，登录页本身约 0.49 MB（旧版本约 0.84 MB，控制台的共用代码就在它的入口文件里），显示 2 秒后再提前下载约 0.29 MB 的数据看板代码，登录后进入数据看板不用再下载代码（旧版本约 66 KB）；已登录的管理员直接打开数据看板，再依次进入使用日志、令牌、渠道、用户、模型管理、个人设置，一共下载约 1.69 MB（旧版本约 1.82 MB），其中这 6 次切换约 0.52 MB（旧版本约 0.49 MB）。第一次进入使用日志要下载 `console-table` 和抽屉组件，第一次进入模型管理要下载约 80 KB 的模型定价编辑器（旧版本它们都在入口文件里），这两步分别比旧版本多等约 0.15 秒和 0.35 秒；渠道列表快约 0.9 秒，令牌、用户、个人设置相差不到 0.05 秒。控制台各页首次打开约 13–18 个 JS/CSS 文件（不算按数据加载的供应商图标小文件；数据看板的 18 个里有 4 个是页面显示之后的空闲预取），同一批最多约 10 个，网站还没开 HTTP/2 时也不会因为文件太碎多排几轮
- 模型广场的详情抽屉、性能图表（VChart）和代码示例（CodeMirror），以及渠道列表的弹窗和抽屉，都在第一次打开时才下载；详情抽屉和渠道编辑器在悬停、聚焦按钮或页面空闲时提前下载。加上入口变小，模型广场首次打开要下载的 JS/CSS 从约 1.87 MB 降到约 0.87 MB，渠道列表从约 1.42 MB 降到约 0.91 MB（gzip；渠道列表空闲时再提前下载约 0.11 MB 的渠道编辑器）
- 构建产物里有 `.br`（前端构建时生成）的静态文件，对接受 brotli 的浏览器直接返回 `.br`，比 gzip 再小约 20%；每种编码各有自己的 ETag（`"<路径>"`、`"<路径>-gzip"`、`"<路径>-br"`），可压缩文件的所有响应都带 `Vary: Accept-Encoding`，旧版本发出的 ETag 仍然能得到 304
- 打开页面被每 IP 页面限流拦下时，浏览器不再显示空白错误页，而是「访问过于频繁，N 秒后自动重试」的中英文提示页，N 秒（最多 60 秒）后自动刷新；脚本、样式、接口请求仍然是空的 429

**发布后建议做的两件事：**

1. 如果 `:3009` 前面有 CDN 或 nginx，且它们不在同一台机器/内网，在 compose 里填 `TRUSTED_PROXIES`（回源网段），否则后端看到的客户端 IP 全是代理 IP。看容器启动日志有没有 `TRUSTED_PROXIES` 相关警告。
2. 确认线上状态：

```bash
# 静态资源：应为 200，Cache-Control 带 immutable
curl -sI https://<你的域名>/static/js/index.$(hash).js | grep -iE "^(HTTP|cache-control|etag)"
# 不存在的 chunk：应为 404，不是 200 text/html
curl -sI https://<你的域名>/static/js/async/nope.js | grep -iE "^(HTTP|cache-control|content-type)"
# 连打 150 次静态资源不应出现 429
for i in $(seq 1 150); do curl -s -o /dev/null -w "%{http_code}\n" https://<你的域名>/static/js/index.$(hash).js; done | sort | uniq -c
# 接受 brotli 时应为 content-encoding: br，并带 vary: Accept-Encoding
curl -sI -H 'Accept-Encoding: gzip, br' https://<你的域名>/static/js/index.$(hash).js | grep -iE "^(content-encoding|vary|etag)"
```

`$(hash)` 换成 `curl -s https://<你的域名>/ | grep -o 'static/js/index[^"]*'` 查到的实际文件名。

---

## 七、流式回复「生成一半报错」「思考链—正文反复」：定制版做了什么

排查结论：两种现象都能由网关自身触发，**不是（或不只是）模型问题**。

| 现象 | 根因（上游代码） | 定制版行为 |
|---|---|---|
| 思考链 → 正文 → 思考链 → 正文 … | 上游渠道在流传输中途返回错误事件（Claude 的 `overloaded_error` 等）时，网关按 500 走**换渠道重试**，但没有检查"已经给客户端发过内容"，于是把第二份完整回答（从思考链开始）**拼接到同一个 HTTP 响应里**，重试几次就重复几次 | 只要已向客户端写出过字节，一律不再重试 |
| 回复中途报错 | 重试耗尽或不可重试时，网关把 JSON 错误体 `c.JSON(...)` **直接拼到已经开始的 SSE 流后面**，客户端 SDK 解析失败 | 改为按协议发送流内错误事件：OpenAI 格式 `data: {"error":…}` + `[DONE]`，Claude 格式 `event: error`，客户端能正确显示错误信息 |
| 回复被截断，客户端却当成已经答完 | 上游（中转站空闲超时、Cloudflare、Kiro 封号等）在发出结束事件前断开时，网关仍按正常结束收尾：OpenAI 补 usage 和 `[DONE]`，Claude 既没有 `message_stop` 也没有错误，Responses 没有 `response.completed`；Responses 上游发出 `error` 或 `response.cancelled` 事件后，转成 Chat / Claude 格式的流同样补一个正常结束；Gemini 流里的 `{"error":…}` 被直接丢弃 | 在结束符前补发一条客户端协议的流内错误（code `upstream_stream_interrupted`，502），日志记一行 `stream interrupted: upstream ended before completion (reason=…)`，消费日志的 `stream_status.response_status` 为 `failed`；已输出的部分照常计费，也不会重试。Responses 上游的 `error` / `response.cancelled` 事件也作为流内错误发给 Chat / Claude 客户端（`error` 带上游的错误信息）。Gemini 流内错误按上游给的状态码和信息报给客户端 |
| 上游回答到一半发来错误事件（不是断开），用户已经收到一部分回答，却整笔退款 | 流里只要出现错误，就按整个请求失败处理 | 1.0 起，Claude、AWS Bedrock 和 Gemini 渠道按已经发给用户的部分扣费，用户同时收到错误提示；一个字都没输出就报错的仍然全部退还，还什么都没发给用户的会按重试设置换渠道。OpenAI 类型渠道的第一个事件就是错误时，以前把错误直接给用户，还可能扣提示词的钱，现在退款并按重试设置换渠道 |
| Gemini 渠道思考和正文混在一起、正文跑进思考框 | Gemini 同一个 chunk 里同时有 thought 和答案时，整个 chunk 被标成 `reasoning_content` | thought 进 `reasoning_content`，答案进 `content` |
| 上游以裸 `[DONE]` 结束时报错 | 解析器把裸 `[DONE]` 切成 `]` 交给适配器 | 正确识别为结束 |
| 生成很久后最后一个 chunk 发不出 | 30 秒写超时只在循环内续期，收尾写入可能撞上过期的超时 | 每次写入都续期 |
| 开了「思维链转内容」时思考文字混进正文 | 第一个思考 chunk 若同时带正文会丢正文；正文之后再出现思考不会重新加 `<think>` | 都处理了，交错思考也能正确包 `<think>` |
| Claude 客户端（`/v1/messages`）的回答中途突然以 `end_turn` 结束，后半段丢失，日志却是正常完成 | 走 OpenAI 类型渠道或 Gemini 渠道时，只要前面出现过 usage，上游中途一个不带 choices 的块（心跳 `data: {}`、只有 usage 或 usageMetadata 的块）就被转成 `message_delta` + `message_stop` | 中途的块不再结束消息，消息由自带 usage 的结束块结束，或在流结束时（带最终 usage）结束 |
| Claude 客户端（`/v1/messages`）走 OpenAI 类型渠道时，回答完了却收不到 `message_delta` 和 `message_stop`（没有 stop_reason 和输出用量），首段不带 id 的工具调用整个收不到；日志是正常完成并照常计费 | 流的最后一块带 choices 却没有 `finish_reason`（usage 块之后上游又发了内容过滤结果或空 delta，或把 usage 放在空 delta 的块里），转换器只在最后一块不带 choices 或带 `finish_reason` 时结束消息 | 流正常结束时消息总会结束：最后一块没能结束消息时，补发 `message_delta`（结束原因、最终 usage）和 `message_stop`，还没开始的工具调用块也在这时发出；流被截断时仍只发流内错误 |
| 客户端关掉 `include_usage`（或 `stream_options` 为空）时，工具调用参数不完整、收不到 `finish_reason` | 上游把 usage 放在最后一段工具调用参数或 `finish_reason` 的那一块里时，这一块只要没有正文就被整块丢掉 | 只丢弃只含 usage 的块；其他块去掉 `usage` 字段后照发 |
| 回复总比上游晚一步：上游停顿时客户端还差最后一段；关掉保活时连响应头都要等上游的第二个事件 | OpenAI 类型渠道的流把每个事件留到上游下一个事件到达才转发 | OpenAI 格式的事件收到就转发；Claude、Gemini 格式的转换仍在流结束时收尾最后一个事件 |
| Claude、Gemini 客户端走 OpenAI 类型渠道、上游不给 usage 时按 0 个输出 token 计费 | 只有 chat/completions 请求会收集回答文本用来估算 | Claude、Gemini 客户端同样按回答文本估算输出 |
| Gemini 原生客户端（`streamGenerateContent`）走 OpenAI 类型渠道时回答为空，只收到一个 `finishReason: STOP` | 上游在角色块或每一块都带 `finish_reason`，转换器把之后的正文当作「结束后又来的数据」丢掉 | 正文照常转发，流结束时用上游最后给的结束原因；已经发出的提前结束原因无法撤回，遇到第一个 finishReason 就停止读取的客户端仍会少字（google-genai 等 SDK 会读到流结束） |
| 流式回答最后一段丢失并报错，使用日志里没有这次请求的消费记录（开了 `ERROR_LOG_ENABLED` 才有一条错误记录）；或日志里有「error handling last response」、用量按估算；非流式请求直接返回 500 `bad_response_body`，不会重试 | 上游（多为中间代理）把 token 数写成 `8.0`、`"8"`，或把 Gemini 的 `finishReason` 写成数字，严格解码失败后整个事件作废 | 值为整数的 token 数和 finishReason 数字照常解码，按上游 usage 计费；带小数的 token 数仍按错误处理，不会按小数计费 |
| Gemini 渠道的非流式请求客户端收到 500 `empty_response` 或 400 `prompt_blocked`，使用日志却记了一条消费并扣费 | 处理器自己写出错误，对外却报告成功，外层照常结算 | 走正常的错误流程：服务器日志记一行 `channel error`（开了 `ERROR_LOG_ENABLED` 时使用日志里还有一条错误记录，没开时使用日志里没有这次请求的记录）、退还预扣、按重试设置决定是否重试（500 会重试，400 不会；换渠道重试成功时，成功那次的消费记录不会带上前一次的拒绝原因 `gemini_empty_candidates`）。这两种情况 Google 都可能按它报告的 token 照样收费（没有 candidates 时是提示词和思考 token，提示词被拦截时是提示词 token），这部分由站点承担，不向用户收费；开了重试时，第一次的空回答站点照样要付，用户只付重试成功的那一次。流式请求和 Gemini 原生格式的非流式请求不变，仍按 Gemini 报告的 token（提示词，以及思考 token）计费：提示词被拦截时客户端拿到没有正文、正常结束的回答；回答没有 candidates 时，原生格式的非流式请求原样拿到 Google 的 200 回答，流式请求在 200 之后收到流内错误 `upstream_stream_interrupted`（Claude 格式是 `api_error`，原生格式是 502 `UNAVAILABLE`），没有正文，消费记录的 stream_status 是 failed |
| Gemini 渠道用 OpenAI 或 Claude 格式调用工具时，参数是 `null`、一个回答里出现多个调用 | 上游按 `partialArgs` / `willContinue` 分段流式输出函数调用参数（Vertex 的 `streamFunctionCallArguments`），逐帧转换把每一段当成一个新调用 | 拼成一个参数完整的调用后再发出，拼接期间照旧发空的 delta；原生格式透传不变 |
| 非流式请求界面没字，或 SDK 报返回的不是 JSON（上游是自建程序，返回的 Content-Type 不是 JSON；或 Chat 请求经 Responses 转发、上游回了 SSE） | 格式转换后（OpenAI 类型渠道的 Claude、Gemini 客户端，强制格式化，Gemini、Claude 渠道的转换，Chat 与 Responses 互转），new-api 生成的 JSON 正文仍带着上游的 Content-Type（`text/html`、`text/event-stream` 等），OpenAI 官方 Node SDK 等按 Content-Type 决定是否按 JSON 解析 | new-api 生成的正文按 `application/json` 返回。原样透传的回答（OpenAI 客户端走 OpenAI 类型渠道、Claude 客户端走 Claude 渠道、Gemini 原生客户端走 Gemini 渠道）仍沿用上游的 Content-Type：上游写错时要在上游改；OpenAI 客户端走 OpenAI 类型渠道的，也可以打开该渠道的「强制格式化」（按 OpenAI 标准格式重新生成正文，上游的非标准字段会被去掉），Claude、Gemini 渠道打开它没有用 |
| 高级自定义渠道（类型 58）把 Responses 请求转给 Chat 程序时，回答被截断，客户端却收到 `response.completed` | 这条转换路径不要求结束事件，上游在 finish_reason 和 `[DONE]` 之前断开（连接被切断或直接关闭）时照常补发 `response.output_text.done`、`response.output_item.done` 和 `response.completed` | 和其他流式路径一样发流内 `error` 事件（`upstream_stream_interrupted`），不再补发完成事件，使用日志的 `response_status` 为 `failed`；收到 finish_reason 就算完成（有没有 `[DONE]` 都一样）；已输出的部分照常计费 |

**上线后怎么确认修好了：**

```bash
# 以前出问题的请求会有这一行；修复后，已开始输出的流不会再出现它
docker compose logs new-api 2>&1 | grep '重试：'
# 流中途出错时的记录（配合 request id 看 received= 是否大于 0）；上游流被截断时是 stream interrupted:
docker compose logs new-api 2>&1 | grep -E 'relay error:|stream ended: reason=|stream interrupted:'
```

如果 `重试：` 仍然频繁出现（针对还没输出内容的请求，这是正常重试），说明某个渠道经常在建连阶段就失败，去后台看渠道的错误日志。

**上游给出原因时，用户在使用日志里能看到回答为什么没有输出：** 模型拒绝回答、内容被上游过滤时，请求照常计费（规则没有变），输出可能是 0，也可能中途停止。这类记录的「详情」列（手机端是卡片最下面一行）第一项用红字写明原因，价格收进后面的「+N」；点开后「拒绝原因」一节（空回答时标题是「原因」）用一句话说可能的原因，不写解决办法，因为办法不止一种，判断也不一定对；导出的 CSV 的「详情」列也带上原因。这些文字可以在后台改（见下面）。

| 用户看到 | 日志接口的 `other.reject_code` | 只给管理员看的原始值 `other.admin_info.reject_reason` |
|---|---|---|
| 模型拒绝回答 | `refusal` | `claude_stop_reason=refusal`、`openai_finish_reason=refusal`（OpenAI 格式的上游原样转来的 Claude 拒绝） |
| 内容被安全过滤拦截 | `content_filter` | `openai_finish_reason=content_filter`、`openai_finish_reason=sensitive`（智谱的安全审核）、`gemini_finish_reason=SAFETY` 等 |
| 提示词被拦截 | `prompt_blocked` | `gemini_block_reason=…` |
| 模型返回空回答 | `empty_answer` | `gemini_empty_candidates` |

- **自己写提示：** 系统设置 → 运维 → 日志维护 →「没有输出时给用户看的提示」。上表四种原因各有两个可选项：「短标题」（列表、手机卡片、CSV，最多 20 个字符）和「说明」（日志详情，可以换行，最多 500 个字符）。留空就用默认文字（灰色显示在输入框里），清空后恢复默认。填写的内容原样显示给所有用户和管理员，不随界面语言翻译，不支持 HTML 和 Markdown，网址也只是文字；以前的日志同样生效；管理员仍能看到原始值。电脑端列表的「详情」列大约放得下 14 个汉字，更长的短标题会显示省略号，鼠标停在上面能看到全文。
- 这些提示存在设置 `log_setting.reject_texts`（JSON，没有数据库变更），权限和审计与其他日志设置相同，多台机器按设置同步的间隔生效。登录后的日志列表接口（`/api/log/self`、`/api/log/`）在 `data.reject_texts` 里带一份，导出接口带在最后一行；没有设置时不带这个字段。公开的 `/api/status` 里没有。
- `reject_code` 在读日志时由原始值推出，不写进数据库。升级前的记录只要当时记了原始值（例如 Claude 的 refusal）就会显示原因；当时没记的，升级后也不会补上。
- 其他原始值（例如站点自己的拦截说明）只有管理员能看到，用户那里不显示任何原因；渠道、重试链路等信息照旧不给用户。
- 从这个版本起才记录原因的回答：OpenAI 类型渠道流式回答的 `content_filter`，OpenAI 格式回答的 `refusal` 和 `sensitive`（流式和非流式），Responses 的 `response.incomplete`（`content_filter`，含 WebSocket 和与 Chat 的互转），Gemini 以 SAFETY、RECITATION、BLOCKLIST、PROHIBITED_CONTENT、SPII、IMAGE_SAFETY、IMAGE_PROHIBITED_CONTENT、IMAGE_RECITATION 结束的回答（流式和非流式），以及 Gemini 没有 candidates 的回答（流式请求，和原生格式的非流式请求）。
- 客户端用 OpenAI、Claude 或 Responses 格式非流式请求 Gemini 渠道时，提示词被拦截或没有 candidates 会直接报错，不计费；开启错误日志时记为一条错误日志，内容是报错信息，不走上表。
- 以下情况仍然没有原因：xAI 的对话补全，Cohere、AWS Nova 渠道，其他自己转换结束原因的渠道（腾讯、智谱 v3、百度、Dify、Coze、Ollama 等），实时语音和音频请求，Gemini 的 `OTHER` 等其他结束原因，OpenAI 回答里只写在 `refusal` 文本里的拒绝，以及上游按正常结束返回、只是没有内容的回答（例如 `finish_reason` 是 `stop`、输出为 0）。
- 计费、退款、重试、模型状态和客户端收到的内容都不变。被动统计（第二十五节）把上面这些回答的结束方式记为 `rejected:content_filter`（`refusal` 记为 `rejected:refusal`，没有 candidates 的记为 `rejected:other`），不再计入首字和耗时分布，和 Claude 的拒绝一样。

**仍然属于上游/模型行为、网关不负责的：** Claude 4 的交错思考（thinking → text → thinking 是模型真实输出）；模型自身的复读/死循环；上游返回 `finish_reason: length`（`max_tokens` 不够）。这类情况修复后仍会原样透传。

---

## 八、分组充值门槛（只有累计充值够的用户才能用某个分组）

**在哪设置：** 系统设置 → 计费 →「分组准入」。每条规则包括：

| 字段 | 含义 |
|---|---|
| 分组 | 要限制的分组（下拉选择，不能选 `auto`） |
| 累计充值门槛 | 和充值页输入的「充值数量」同一个单位（例如「最低充值 50」的那个 50）。填 `0` 表示**只有白名单里的用户能用** |
| 开始时间、结束时间（可选） | 只算这段时间内到账的充值。**办新充值活动要填开始时间**，见下面「新充值活动」。都不填就是一直以来的全部充值 |
| 白名单用户 | 每行一个，或用逗号、空格分隔。纯数字按**用户 ID** 处理，其它按**用户名**处理；用户名本身是数字时在前面加 `@`（`@123` 表示用户名 123）。保存时服务器把用户名换成 ID，之后**只按 ID 判断**（用户改名不影响，别人改成同名也冒充不了） |

另有一个开关「兑换码计入充值」（默认开）：用户兑换过的兑换码按额度折算后计入累计充值。卡密是靠卖的就保持开启；如果兑换码多是免费发放的，可以关掉，再把需要的人加白名单。

**谁能用被限制的分组（满足任一即可）：**
1. 管理员和超级管理员；
2. 用户自己的分组就是这个分组（你在用户管理里把他设成这个分组，或订阅套餐把他升级到了这个分组）；
3. 在这条规则的白名单里；
4. 累计充值 ≥ 门槛（规则有活动时间的，只算活动时间内的充值）。

**累计充值怎么算：** `top_ups` 表里所有**成功**订单的充值数量之和（Creem 订单按额度折算；订阅套餐的购买记录不算），加上（开关开启时）用过的兑换码额度。`top_ups` 表不受「清理历史日志」影响，清日志不会让用户的累计充值清零。**后台手动给用户加的额度不算**：线下收款、手动加额度的用户请加白名单。充值活动（第三十一节）赠送的额度也不算：订单只按充值数量计入，用了活动折扣的订单同样按充值数量计入。

**新充值活动（2027-01 起）：** 例如「1 月 1 日 0:00 起新充值满 10，就能用限免分组」：编辑这个分组的规则（或添加一条），门槛填 10，开始时间选 1 月 1 日 00:00，保存。

- 按**到账时间**算：开始那一秒起算，到结束时间为止（结束那一秒不算）。开始前下单、活动期间付款的算；后台补单按补单的时间算。很早的版本没有记到账时间的订单，按下单时间算；
- 兑换码按兑换的时间算，同样受「兑换码计入充值」开关控制；
- 填了开始时间，**所有用户都从 0 开始算**，以前充过多少都不算（只填结束时间的，结束前的所有充值都算，包括以前充的）。给正在用的分组加上开始时间，老用户会立刻用不了，要新充值达到门槛才恢复。不想影响老用户，就给活动单独建一个分组；
- 活动开始之前就保存了规则的，这个分组从保存起就锁住，到开始时间后充值才能解锁；
- 结束后没参与的人不能再参与，**已经达到门槛的人可以继续用**（只要这条规则的时间和门槛不再改）。要全部关掉，把门槛改成 0 并清空两个时间（只有白名单能用）。**不要直接删掉规则**，删掉就等于没有限制，所有人都能用；
- 一个分组只能有一条规则，不能同时要求「累计充值」和「新充值」。再办一次活动，要把开始时间和结束时间一起改成新的；保存后上次达标的人也从 0 开始算，会立刻用不了。想保留他们，就保留原来的规则，给新活动单独建一个分组，或先把他们加进白名单；
- 时间按你浏览器的时区填写和显示，页面上写明了时区；调用接口时的报错按服务器时区（`TZ`）显示；
- 退回旧版本（`custom-4e4ead1` 及以前）时，旧程序不认识活动时间，会按全部累计充值判断。

**用户那边看到什么：**
- 有活动时间的规则：创建令牌时显示「需累计充值 10（当前 3） · 只计算这段时间的充值：2027-01-01 00:00:00 UTC+08:00 起」，模型广场显示「新充值 ≥ 10」（还没开始时带「未开始」），接口报错 `分组 限免分组 需要从 2027-01-01 00:00 UTC+08:00 起累计充值满 10 才能使用（当前累计 3）`。结束后，创建令牌时显示「充值活动已结束」，模型广场显示「受限」，接口报错说明活动已于何时结束；
- 创建/编辑令牌时，不满足条件的分组显示为灰色锁定，并写明原因（例如「需累计充值 50（当前 30）」）；
- 模型广场里被限制的分组带「累计充值 ≥ 50」或「受限」（仅白名单，或充值活动已结束）标记，价格照常展示；
- 已有令牌绑定在被限制的分组上、但用户不满足条件时，调用返回 HTTP 403：`分组 svip 需要累计充值满 50 才能使用（当前累计 30）`。**开启规则前想清楚这一点。**
- 令牌选 `auto`（自动分组）时，不满足条件的分组会被自动跳过。
- 视频续作、Midjourney 放大/变换等基于旧任务的请求会沿用原任务的渠道；如果这个渠道只服务于用户当前无权使用的分组，请求同样会被拒绝。

**生效时间：** 规则保存后本机立即生效，多节点部署下其它节点最多 60 秒（`SYNC_FREQUENCY`）。用户刚充值后累计金额立即刷新；极少数并发情况下最多延迟 2 分钟（`USER_TOPUP_TOTAL_CACHE_TTL`，默认 120 秒）。

---

## 九、「优先订阅」用完订阅额度不走钱包：定制版做了什么

**现象：** 扣费偏好为「优先订阅」的用户，订阅额度不够时报 `订阅额度不足或未配置订阅: subscription quota insufficient, need=5000`，而不是改扣钱包。

**根因（上游 bug）：** 套餐的「额度用尽后允许使用钱包余额」会在购买时复制到用户订阅上（`user_subscriptions.allow_wallet_overflow`）。这一列是 rc.12 才加的，老订阅在加列时是 NULL（等于允许）。但上游每次扣订阅额度都是整行保存，Go 把 NULL 读成 `false` 再写回去，**老订阅第一次被使用就被改成了「不允许回退钱包」**；只要用户还有一个这样的有效订阅（试用套餐有效期到 3025 年），就永远不会再回退钱包。另外，后台修改套餐的这个开关，也不会影响已经买了的人。

**定制版的修复：**
1. 扣减、重置订阅额度时只更新变动的列，不再把 NULL 改成 0；
2. 判断能否回退钱包时看**套餐当前的设置**（开着就允许），而不是购买时的快照；只有套餐已被删除时才看快照。所以你在后台改套餐开关，立即对所有已购用户生效；
3. 如果套餐确实关掉了「额度用尽后允许使用钱包余额」，用户会看到更明确的提示：`订阅额度不足，且当前订阅套餐不允许额度用尽后使用钱包余额`。

升级后无需改数据，之前被误改成 0 的订阅会自动恢复回退钱包（只要它的套餐开关是开着的，默认就是开着）。

**另一个相关问题也一并修了：** 请求实际花费超过订阅剩余额度时（预扣时够、结算时不够），上游会结算失败，超出部分既不扣订阅也不扣钱包。现在订阅先扣到用完，超出部分在套餐允许时转扣钱包（和钱包结算一样，余额不足会记为欠费），这部分记录在该条使用日志数据的 `wallet_quota_deducted` 字段里；套餐不允许回退钱包时，超出部分仍不收费，但会在服务器日志里记一条。

**想在升级前先确认某个用户的情况（MySQL）：**

```sql
SELECT us.id, sp.title, us.amount_total - us.amount_used AS remain,
       us.allow_wallet_overflow AS sub_flag, sp.allow_wallet_overflow AS plan_flag
FROM user_subscriptions us LEFT JOIN subscription_plans sp ON sp.id = us.plan_id
WHERE us.user_id = <用户ID> AND us.status = 'active' AND us.end_time > UNIX_TIMESTAMP();
```

`sub_flag = 0` 而 `plan_flag` 是 1 或 NULL，就是被上游 bug 误改的订阅，升级后自动恢复。`plan_flag = 0` 说明套餐本身关掉了回退钱包，到后台「订阅套餐」里打开「额度用尽后允许使用钱包余额」即可。

---

## 十、渠道限额（按额度或次数，用满就停用，可每天重置）

**在哪设置：** 渠道管理 → 渠道那一行的操作菜单 →「额度限制」。可以设置：

| 项 | 说明 |
|---|---|
| 用量限额 | 这个渠道最多能消耗多少额度（和「已使用」列同一个单位，例如 $1000）。填 0 = 不限 |
| 次数限额 | 这个渠道最多能处理多少次计费请求（例如 500 次）。填 0 = 不限。两个限额可以只设一个，也可以都设，**任意一个先用满就停用** |
| 每日重置 | 打开后按天计算：每天 0 点（容器时区，compose 里是 `TZ=Asia/Shanghai`）额度和次数都清零，第二天又能用到限额 |
| 自定义报错 | 分组里的渠道都达到限额时返回给调用方的提示，留空时默认是「该分组已达限额，请切换为其它分组」 |

弹窗里能看到当前用量，也可以点「重置用量」手动清零。渠道列表的状态列会显示「已达上限」，「已使用/剩余」列下面会显示「限额 已用 / 上限」（开了每日重置还会带「每天」标记）。

**达到限额后会怎样：**
- 这个渠道不再被选中，同分组的其它渠道照常使用（优先级低的渠道会顶上）；
- 分组里所有渠道都达到限额时，调用返回 HTTP 429，`code` 为 `channel_quota_exhausted`，`message` 为你设置的自定义报错；
- 令牌用 `auto` 分组时会自动换到下一个分组，全部分组都用不了才报错；
- 基于旧任务的续作/放大请求，如果原渠道已达限额，也会返回这个报错。

**注意：**
- 额度按每次请求**结算后的实际扣费**累计（退款会减回去）；次数按**完成的请求**累计，每个请求算 1 次（价格为 0 的请求也算），异步任务失败退款时次数减回去，结算时补扣差额不算新请求。并发很高时可能略超限额（最后几个同时进行的请求会全部完成）；
- 不扣费分组（第十一节）的请求同样计入渠道的额度和次数；
- 只统计**设置限额之后**的用量；「已使用」列里的历史总用量不受影响；
- 多节点部署时，其它节点最多约 12 秒后看到最新用量（每个节点先在内存里加起来，每 1.5 秒写一次数据库，见第四十四节第 4 条）。

---

## 十一、不扣费分组（福利分组）

**在哪设置：** 系统设置 → 计费 →「分组计费」。每个分组一个开关：**扣费**（默认）/ **不扣费**。

**设为不扣费的分组：**
- 用户调用时**不扣**钱包余额、不扣订阅额度、不扣令牌额度；余额是 0 的用户也能用；
- **照常累计**：渠道的「已使用」、渠道限额（第十节）的用量、使用日志里的花费（日志里标「免费分组」），用户的「已用」统计也会增加；
- 模型广场里这个分组带「不扣费」标记。

**建议搭配：** 给这个分组的渠道设一个**每日重置的渠道限额**（第十节），就是「每天限量的免费福利」，用完了当天自动停，第二天恢复；再配合分组准入（第八节）控制谁能用。

**注意：**
- 按「最终实际使用的分组」判断：令牌用 `auto` 时，如果实际落在不扣费分组，就不扣费；先在收费分组预扣、重试后落到不扣费分组的，预扣会全部退回；
- **Midjourney 请求不受这个开关影响，照常扣费**（它的退款逻辑会直接退钱包，免费会被反向利用）；
- 令牌本身设置了额度上限且已用完的，仍会被令牌额度检查拦下。

---

## 十二、旧定价一键转为计费表达式

**升级后先检查一件事：** 以前在模型定价编辑器里点到「计费表达式」标签页时，会自动填一个占位表达式 `tier("base", p * 0 + c * 0)`；如果当时直接保存，这个模型就会**按 $0 计费**（表达式优先于旧的按次/按量价格）。新版已修复这个问题，「全部转换」时会把这类模型单独列为「可疑」，并按它们还保存着的旧价格重新转换。

**怎么转换：** 系统设置 → 计费 →「模型定价」→「全部转换为计费表达式」。
1. 先弹出预览，列出：将要转换的模型（及生成的表达式）、可疑的 $0 表达式（及替换成什么）、跳过的模型（及原因）；
2. 确认后一次性保存（和手动保存走同一个事务，有人同时在改定价会提示冲突、什么都不写）；
3. 旧价格仍然保留，单个模型想切回旧模式还能切回去。

**转换规则：** 按次模型（设置了固定价格）转成 `tier("request", fixed(价格))`；按量模型按倍率转成 token 单价表达式（含缓存等）。规则和单个模型的「转换为计费表达式」完全一样。

**不能自动转换、会被跳过的：** 异步任务模型、视频模型、名字带 realtime 的模型、OpenRouter 上默认价格的 Claude、Gemini/OpenAI 音频价格冲突的模型、只有补全倍率没有输入价格的模型、模型映射有问题的模型。这些请在编辑器里手动处理。

**模型广场的分类：** 表达式只按次收费（全部是 `fixed(...)`）的模型归入「按次计费」并显示每次价格；按 token 的表达式归入「按量计费」；按次和按 token 混合的仍算按量计费。


---

## 十三、长请求保活（每隔 N 秒发送心跳，和 OpenRouter 一样）

**解决什么：** 推理模型、画图、视频等请求可能几十秒甚至几分钟才出第一个字。这期间连接上一个字节都没有，客户端（或宝塔/nginx/CDN 等反向代理）会按「读超时」把请求断掉，用户看到的是超时报错，而上游其实还在生成。

**在哪设置：** 系统设置 → 模型 → 全局模型配置：
- 「保持连接心跳」：总开关，打开后**流式请求**生效；
- 「Ping 间隔（秒）」：连续这么多秒没有任何输出才发一次，范围 1–3600，**默认 10**（本版本起，以前默认 60），建议 10–30。**不要设成 60 或更大**：nginx（宝塔）`proxy_read_timeout`、AWS 负载均衡的空闲超时默认都是 60 秒，60 秒才发第一个心跳就和代理的超时撞在一起，谁先到只差几毫秒，实测仍有请求在 60 秒被代理断开（504）（设为 ≥60 时页面会给出提示）。在后台改过间隔的站点沿用自己保存的值；
- 「非流式请求也保活」：总开关打开后才能勾选，打开后**非流式请求**也生效。

**会发什么：**

| 请求类型 | 发送内容 | 客户端看到的 |
|---|---|---|
| 流式 · Claude 格式（`/v1/messages`） | `event: ping` + `data: {"type": "ping"}` 事件，和 Anthropic 官方 API 自己发的一字不差 | Anthropic 官方 SDK（Python / Node）在流的任何位置都会跳过它。Claude Code 从 2.1.196 起有「5 分钟收不到事件就断开重发」的空闲看门狗，它只认事件、不认注释行，所以以前的 `: PING` 保不住它；2.1.222 修了「设置了自定义 `ANTHROPIC_BASE_URL` 时，收到 ping 仍按空闲超时断开」的问题，用户要升级到 2.1.222 或更新 |
| 流式 · Responses 格式（`/v1/responses`，Codex） | 第一个事件（`response.created`）之前：`: PING` 注释行；之后：`event: keepalive` + `data: {"type":"keepalive"}` 事件 | Codex 每收到一个 data 事件就重新开始 300 秒空闲计时（注释行不算），不认识的事件类型直接跳过；OpenAI 官方 Node SDK 本身就定义了这个 `keepalive` 事件；Python SDK 把它原样交给调用方（`event.type == "keepalive"`），按 `type` 分支的代码不受影响。第一个事件之前仍发注释行，因为 Python / Node 两个官方 SDK 的 `client.responses.stream()` 在 `response.created` 之前收到任何事件都会直接报错 |
| 流式 · 其他（chat/completions、图片流式） | `: PING` 注释行 | 标准 SSE 解析器（OpenAI 官方 SDK 等）会忽略注释行，实测正常 |
| 非流式（JSON） | 在 JSON 正文前发换行符 `\n` | JSON 允许前导空白，`json.loads` / `JSON.parse` / 各官方 SDK 都能正常解析 |

只在「静默满 N 秒」时才发，正常出字的流不会多出心跳；流式心跳只插在两个事件之间，不会把一个事件拆开。心跳事件和注释行一样不算正文：只发过心跳时仍会换渠道重试。

**Codex 仍可能断开的一种情况：** 上游在 `response.created` 之前就沉默超过 300 秒（上游排队，或第一个渠道一直不回响应头、拖到超时才换渠道）。这一段只能发注释行（原因见上表），Codex 会按空闲超时断开重连。遇到这种情况，让用户在 Codex 的 `~/.codex/config.toml` 里对应的 `[model_providers.<名字>]` 下加 `stream_idle_timeout_ms = 900000`（毫秒）；Claude Code 对应的是环境变量 `CLAUDE_STREAM_IDLE_TIMEOUT_MS`。

**适用范围：**
- 流式：OpenAI 格式（chat/completions、responses、图片流式）、Claude 格式；
- 非流式：OpenAI 格式（chat/completions、responses、图片生成/编辑、embeddings、rerank）、Claude 格式，以及**插件接管的同步任务**（如视频/图片插件在 `/v1/responses`、`/v1/images/*` 上的同步请求，这类请求可能要等几分钟）；
- **不发**心跳：音频（TTS 返回二进制、转写可能是纯文本；只有 `stream_format: sse` 的流式 TTS 仍沿用旧的 `: PING`）、Realtime、**Gemini 原生格式**（流式：Google 官方 Python SDK 遇到注释行会解析报错；非流式：心跳之后若出错，Google SDK 会静默返回空结果而不报错，比超时更糟）、Midjourney / 视频提交等本来就很快返回的任务接口。

**一定要知道的副作用（和 OpenRouter 相同）：** 心跳一旦发出，HTTP 状态码就已经是 200 了，无法再改。所以：
- 之后如果出错（比如上游 400/429/500），非流式请求会收到**状态码 200 + `{"error": {...}}` 错误体**，流式请求会收到流内的错误事件；
- 实测各官方 SDK 对「200 + 错误体」**都不会抛出原本的错误类型、也不会自动重试**：Python/Node 的 OpenAI SDK 返回 `choices` 为空的对象（再取 `choices[0]` 才报 TypeError），Anthropic SDK 返回 `content` 为空的消息。流式的流内错误事件则能正常抛错。这就是「非流式请求也保活」单独设开关、默认关闭的原因——只在用户确实常被超时困扰时再打开；
- 后台日志、渠道亲和、模型限流统计里记录的仍是真实的错误状态码，不受影响；
- **只发过心跳、还没输出正文时上游失败，仍然会自动重试其他渠道**（以前开了 Ping 之后，只要发过一次心跳就不再重试，这次一并修了）。

**哪些客户端能被救：** 心跳解决的是「读超时」（两次收到数据之间的最长间隔）。实测：Python 的 OpenAI / Anthropic SDK（httpx 读超时）、Node 的 Anthropic SDK、Node 的 OpenAI SDK **流式**请求都能被保住；Node 的 OpenAI SDK **非流式**请求用的是「总超时」，心跳救不了，只能让用户调大 `timeout`。Google 官方 SDK（Python / Node）走 Gemini 原生格式，不发心跳，也只能调大超时。

**反向代理：** 心跳响应都带 `X-Accel-Buffering: no`。只有**一层** nginx（宝塔）直接反代 new-api 时，nginx 会立即转发，不用改配置。

**两层 nginx 串联**（例如 国内宝塔反代 → 美国服务器上的 nginx → new-api）要改外层：nginx 默认不会把 `X-Accel-*` 响应头转给下一层，外层收不到这个头；外层如果还用 nginx 默认的 HTTP/1.0 回源，心跳（连同普通流式输出）会被攒到请求结束才一起发出。在外层 API 所在的 `location` 里加：

```nginx
proxy_http_version 1.1;
proxy_buffering off;
proxy_read_timeout 3600s;
proxy_send_timeout 3600s;
```

或者让外层直接反代 new-api 的 `3009` 端口，去掉中间那层（再用防火墙只放行外层的 IP）。另外宝塔自带的 `/www/server/nginx/conf/proxy.conf` 通常在 http 级别把超时设成 60 秒，超时要写在 API 实际走的那个 `location` 里才稳妥。每一层都用下面的命令核对实际生效的值：

```bash
nginx -T 2>/dev/null | grep -nE "proxy_pass|proxy_(read|send|connect)_timeout|proxy_http_version|proxy_buffering"
```

如果心跳仍被攒住，再检查是否配置了 `proxy_ignore_headers ... X-Accel-Buffering`（会让这个头失效），或者前面还有会缓冲响应的 CDN。

**504 / 524 排查：** 心跳只保护「用户 ↔ new-api」这一段，管不到「new-api ↔ 上游」。
- 先看报错是谁发的：响应头里有 `X-Oneapi-Request-Id`，说明是 new-api 转发的上游错误；没有，就是某层 nginx / CDN 自己产生的。
- `Deadline expired before operation could complete.`（code 504）：Google（Gemini / Vertex）服务端的截止时间到了。在该渠道 → 请求与响应 → 覆盖规则 → 请求头覆盖 里加 `{"X-Server-Timeout": "1700"}`（单位秒，要小于 `RELAY_RESPONSE_HEADER_TIMEOUT`，默认 1800），先在一个渠道上观察效果。第三方中转渠道要对方把这个头转发给 Google 才有效。
- 524 只有 Cloudflare 会发：通常是挂在 Cloudflare 后面的上游中转站约 100 秒没输出。让用户对长回答用流式，或把这类模型换到不走 Cloudflare 的渠道。
- 504 / 524 **不会**换渠道重试（请求可能其实已在上游完成，重试会重复计费、等待时间翻倍）。确实要重试，可在渠道的「状态码映射」里写 `{"524":"502"}`，并把「重试次数」设为 ≥1。
- 在 compose 里加 `ERROR_LOG_ENABLED=true` 后，使用日志 → 通用日志 → 类型「错误」能看到每次失败的渠道、模型、是否流式和用时；也可以先用 `docker logs new-api-alpha-us 2>&1 | grep -E "status code: (504|524)"` 按渠道统计。
- 用户等了约 60 秒就报错：多半是某层 nginx 还是默认 60 秒；约 100–125 秒：Cloudflare；约 300 / 600 秒：Google 默认截止时间或客户端自己的超时。
- `STREAMING_TIMEOUT` 的单位是秒，写 `1800000` 等于约 20.8 天，想要 30 分钟应写 `1800`。
- 回答总在同一个时长中途断开，日志是 `context deadline exceeded (Client.Timeout ...)`：检查是否设了 `RELAY_TIMEOUT`。它是每个上游请求的总时限，包含读完回答（流式也算），到点就断开，建议保持 0（见 `.env.example`）。

**客户端断开后，上游请求随之取消：** 以前只有流式请求、而且要等上游开始返回之后，客户端断开才会关掉上游连接；非流式请求（以及上游还没返回响应头的那段时间）里客户端走了，上游照样把整段回答生成完，用户还会被扣费。例如 Claude Code 的非流式回退每 300 秒重发一次，被放弃的那几次都在上游跑完、都计了费。现在客户端一断开（关页面、点停止、客户端超时重发），new-api 立刻取消对应的上游请求，流式和非流式都一样：
- 不换渠道重试（请求策略记录里是 `client_gone`），不记渠道错误日志、不触发自动禁用，也不计入模型健康统计；
- 上游还没开始返回就断开的：预扣额度全额退还，用户不扣费；流式已经在接收上游输出的：和以前一样按已收到的部分结算（用 Gemini 原生格式出图、价格按张数算的除外：断开时不少于预扣的张数）；
- 日志里是 INFO 级别的 `upstream request cancelled, client disconnected:`、`relay stopped, client disconnected:`，流式是 `stream ended: reason=client_gone`，不会再报成 `scanner error` 或渠道错误；
- `RELAY_RESPONSE_HEADER_TIMEOUT`（默认 1800 秒）和上面的心跳都不变。

计费上的取舍：上游一般仍会按断开前已经生成的 token 向运营方收费，而用户不为放弃的请求付钱，这部分由运营方承担；换来的是上游不再把没人要的回答整段生成完（以前这部分上游全额收费）。前面如果有 nginx，别开 `proxy_ignore_client_abort on`，否则 nginx 不会把客户端断开传给 new-api。

**注意：** 和其他后台设置一样，一旦点过保存，就以数据库里的值为准。代码默认值是：总开关关、间隔 10 秒（本版本起，以前是 60 秒）、非流式关；没在后台保存过间隔的站点，升级后按 10 秒。

**上线后怎么确认生效（把 `<令牌>`、`<模型>` 换成实际值，挑一个首字较慢的模型）：**

```bash
# 流式：首字出来之前应每隔 N 秒看到一行 ": PING"
curl -N https://<你的域名>/v1/chat/completions \
  -H "Authorization: Bearer <令牌>" -H "Content-Type: application/json" \
  -d '{"model":"<模型>","stream":true,"messages":[{"role":"user","content":"写一首长诗"}]}'

# Claude 格式：首字出来之前应每隔 N 秒看到 "event: ping" 和 "data: {"type": "ping"}" 两行
curl -N https://<你的域名>/v1/messages \
  -H "x-api-key: <令牌>" -H "anthropic-version: 2023-06-01" -H "Content-Type: application/json" \
  -d '{"model":"<模型>","max_tokens":4096,"stream":true,"messages":[{"role":"user","content":"写一首长诗"}]}'

# 非流式：等待期间每隔 N 秒收到一个空行，最后是完整 JSON
curl -N https://<你的域名>/v1/chat/completions \
  -H "Authorization: Bearer <令牌>" -H "Content-Type: application/json" \
  -d '{"model":"<模型>","messages":[{"role":"user","content":"写一首长诗"}]}' | cat -A | head
```

---

## 十四、模型广场按「基础模型」合并变体

**效果：** 模型广场里同一个基础模型只显示一张卡片。比如 `[按次]claude-opus-4-6`、`[按次]claude-opus-4-6-thinking-high`、`[正价kiro]claude-opus-4-6-thinking-max` 都归到 `claude-opus-4-6` 这张卡。下面两种写法也并到同一张卡：
- **版本号写法不同**：`claude-opus-4-5` 和 `claude-opus-4.5`、`claude-3-5-sonnet` 和 `claude-3.5-sonnet`、`doubao-1-5-pro` 和 `doubao-1.5-pro` 是同一个模型；大小写不同（`DeepSeek-V3` / `deepseek-v3`）、名称前多一段 `厂商/`（`deepseek-ai/DeepSeek-V3`、`hf:deepseek-ai/DeepSeek-R1-0528`）也算同一个。`glm-4-9b`、`llama-3-8b` 这类参数量、日期、`gpt-4-32k` 这类上下文长度不受影响。名称和版本号之间的 `-`（`llama-3.3-70b-instruct` 与 `llama3.3-70b-instruct`、`qwen3-32b` 与 `qwen-3-32b`）不算同一种写法，仍是两张卡。
- **带日期的快照**：`gpt-4o-mini-2024-07-18` 并到 `gpt-4o-mini`，`tts-1-1106` 并到 `tts-1`，`claude-opus-4-5-20251101` 并到 `claude-opus-4-5`，`[按次]deepseek-v4-flash-0731` 并到 `deepseek-v4-flash`（线路「按次」、变体 `0731`），`kimi-k2-thinking-251104` 并到 `kimi-k2`（变体 `thinking · 251104`）。日期原样作为变体名，排在 thinking 等具名变体之后，新的在前。

展示方式：
- 卡片正面：标题、供应商、其他写法（「也写作 …」）、各线路（名称开头的 `[...]` 标签）及其最低价、变体标签、综合状态条；
- 点「展开」：卡片所在行的下方展开一个整行面板，按线路分组列出每个变体，每行显示变体名和**完整模型名**，以及价格、状态条、延迟、吞吐；「复制」复制的是完整模型名，「详情」打开原来的模型详情；
- 表格视图同样按家族一行、点 ▸ 展开；只有一个变体的模型照常显示；
- 搜索时输入任一写法都能找到整张卡：搜 `claude-opus-4-5` 也会列出 `claude-opus-4.5` 的成员，搜 `claude-opus-4.5` 或 `claude-opus-4.5-2025` 能找到 `claude-opus-4-5-20251101`，带线路标签搜 `[正价kiro]claude-opus-4-5` 能找到 `[正价kiro]claude-opus-4.5`。

**只影响展示**：用户调用、计费、日志里用的模型名一律不变。

**卡片标题：** 用成员里最多的那种写法（去掉线路标签、变体后缀和日期后），例如 3 个成员写 `claude-opus-4.5`、2 个写 `claude-opus-4-5` 时标题是 `claude-opus-4.5`，另一种写法显示为「也写作 claude-opus-4-5」（只列出确实有成员叫这个名字的写法）。数量相同时依次看：不带线路标签的模型用的写法；不带 `厂商/` 前缀的；厂商自己 API 的写法（Anthropic、字节跳动、NovelAI、快手、Mistral 以及同步来的「Volcengine Ark」「Volcengine Ark Coding Plan」用 `-`，其他厂商用 `.`）；全小写的；字母顺序。没有任何成员正好叫这个名字时（比如只有 `doubao-seed-1-6-250615` 和 `doubao-seed-1-6-251015`），标题用最新快照的完整名称，它的变体标签排在最前。标题按模型广场里这一组的全部成员来定，搜索或筛选时卡片不会改名。卡片的供应商是标题模型的供应商（筛选后标题模型不在结果里时，取显示出来的第一个成员），它没有供应商时取显示出来的成员里最多的那个。

**哪些日期会并入：** 只看名称末尾（变体后缀去掉之后），每个名称最多一个日期，另外可以再带一个 Vertex 的 `@001` 这类版本号：

| 写法 | 例子 |
|---|---|
| `-YYYY-MM-DD` | `gpt-4o-mini-2024-07-18`、`qwen-plus-2025-07-28` |
| `-YYYYMMDD`、Vertex 的 `@YYYYMMDD` | `claude-opus-4-5-20251101`、`claude-opus-4-5@20251101`、`hunyuan-2.0-thinking-20251109` |
| `-YYMMDD` | `doubao-seed-1-6-250615`、`glm-4-flash-250414`、`kimi-k2-thinking-251104` |
| `-MMDD` | `tts-1-1106`、`deepseek-v4-flash-0731`、`grok-4-0709` |
| `-YYMM` | `mistral-large-2411`、`qwen3-235b-a22b-instruct-2507` |
| `-MM-DD`、`-MM-YYYY`、`-YYYY-MM`、`-YYYYMM` | `gemini-2.5-pro-preview-05-06`、`command-r-08-2024`、`jamba-large-1.7-2025-07`、`deepseek-v4-flash-202605` |
| Vertex 的 `@2411`、`@2411-001`、`@001` | `codestral@2405`、`mistral-large@2411-001`、`text-bison@002`；`mistral-small-2503@001` 显示为「2503 · 001」 |
| Gemini / Imagen / Veo 的 `-001`、`-002` 版本 | `gemini-2.0-flash-001`、`imagen-4.0-generate-001` |
| `-latest` | 只有同页已有这个模型、并且它带版本号或有带日期的快照时才并入（`claude-3-5-sonnet-latest`、`qwen-plus-latest`）；`gemini-pro-latest`、`chatgpt-4o-latest`、`claude-opus-latest`、`chat-latest` 不并 |

**不会并入的：** `text-embedding-ada-002`、`text-embedding-004`、`davinci-002`、`lyria-002` 这类 `-00N` 是模型名的一部分；日期不在末尾的（`gpt-4-1106-preview` 是 GPT-4 Turbo 预览版，不是 `gpt-4` 的快照；`kimi-k2-0905-preview`、`o3-mini-2025-01-31-high`、`qwen-plus-2025-12-01-us`）；最后一段带 `:` 的名称（`ft:…`、Bedrock 的 `-v1:0`、`:free`）；思考预算（`-thinking-1024`，以及 Gemini 名称里不在 `-exp`/`-preview` 后面的 4 位数字，如 `gemini-2.5-flash-1024`）；Qwen 2507 新权重写在 MoE 规格后面的 4 位数字（`qwen/qwen3-235b-a22b-2507`、`qwen/qwen3-30b-a3b-2507` 是 Instruct-2507，和 4 月的 `qwen3-235b-a22b` 不是同一个模型，单独一张卡；它和通义自己写的 `qwen3-235b-a22b-instruct-2507` 也是两张卡）。只有月日、没有年份的日期（`0125`、`1106`）排在带年份的日期之后，按月日从大到小；跨年时顺序可能不对（`gpt-3.5-turbo` 的 `0125` 是 2024 年的，却排在 2023 年的 `1106` 后面）。

**供应商：** 没有在「模型管理」里建记录、或记录里没选供应商的模型，按名称自动识别供应商。规则按固定顺序逐条匹配：`tts-1`、`whisper`、`text-embedding-3-*`、`text-embedding-ada-002`、`omni-moderation`、`dall-e`、`gpt-image`、`sora`、`codex`、`o1`/`o3`/`o4`、`gpt4`/`gpt5` 这类不带 `-` 的写法等都归 OpenAI；Gemma、Imagen、Veo、Lyria、Nano Banana 归 Google；`text-embedding-v*`、通义、万相、QwQ 归阿里巴巴；Seedream、Seedance 归字节跳动，即梦（Dreamina）归即梦。同时去掉了误判：`tongyi-*` 不再算零一万物，`veo3`、`hailuo3` 不再算 OpenAI，`gpt-5.3-codex-spark`、`muse-spark` 不再算讯飞，`inkling` 不再算快手，`gpt-sovits`、`gpt4all`、`tinyllama` 不再算 OpenAI / Meta。名称是 `平台/模型` 时先看斜杠后面的模型名，平台名不决定供应商（`llamagate/nomic-embed-text` 不再算 Meta，`mistral/gpt-oss-120b` 算 OpenAI，`qwencloud/MiniMax-M2.5` 算 MiniMax）；模型名认不出时才看斜杠前的原厂名（`deepseek-ai/janus-pro-7b` 算 DeepSeek）。`@cf/` 开头的 Cloudflare 模型按原厂商归类（`@cf/qwen/...` 归阿里巴巴），认不出原厂商的才归 Cloudflare。微调模型按它名字里的基础模型归类（`hermes-3-llama-...` 算 Meta）。
- 在「模型管理」里建了记录的模型：记录里选了供应商就以记录为准；**记录里没选供应商时也按名称识别**（只看上面的名称规则，不看渠道类型）。比如为了加描述给 `tts-1` 建了记录、没选供应商，它照样显示 OpenAI；按前缀、后缀或包含规则建的记录，匹配到的每个模型各自按自己的名称识别。名称认不出供应商的仍不显示供应商。想显示别的供应商，在记录里选上即可（下拉框里有内置供应商）。升级前，没选供应商的记录会让模型不显示供应商，现在不再这样。
- 用「同步官方元数据」后，记录里的供应商是官方数据里的名字。阿里巴巴、智谱、Moonshot、MiniMax 在官方数据里叫 `Alibaba`、`Z.AI`、`Moonshot AI`、`MiniMax (minimax.io)` 等；保存了这些供应商后，自动识别的同公司模型也归到它们名下，不会再多出一个「阿里巴巴」。官方数据把个别模型记在托管平台名下（例如 `deepseek-v4-pro`、`deepseek-v4-pro-0813` 记为 `Tencent TokenHub`），这类卡片会显示托管平台；需要时在模型管理里改这些记录的供应商。

**左侧筛选栏：** 可以单独显示或隐藏「分组」「供应商」「模型标签」「定价类型」「端点类型」五个筛选项，手机上的「筛选」抽屉也跟着变。默认显示分组、供应商、定价类型，隐藏模型标签和端点类型（老站点升级后也是这样，需要时手动打开）。隐藏的筛选项不显示也不生效：链接里带的 `?tag=`、`?endpointType=` 等参数会被忽略。五个都隐藏时左侧栏整个不显示。

**排序（rc.52 起）：** 排序菜单多了上游的「推荐」「请求最多」「Token 最多」，默认是「推荐」。推荐顺序由 root 在 控制台 → 模型 →「模型广场排序」里设置（手动排序、使用最多、置顶 + 使用最多）；没设置时（默认手动排序、列表为空）卡片顺序和原来默认的按名称排序一样。系列卡片排在它当前显示出来的成员里排名最靠前的那个的位置（例如把 `[按次]x-thinking` 排在第一，整张 `x` 卡片就排在最前），没有成员在列表里的卡片按名称排在后面；卡片里线路和变体的顺序不变。接口只给顺序、不给用量数字，所以不能按一张卡所有变体的用量之和来排。「请求最多」「Token 最多」「使用最多」按最近 1 / 7 / 30 天（默认 7 天）的用量排，用量来自数据看板的统计（`DataExportEnabled`，默认开），没有用量数据时按名称排。用量缓存 5 分钟，同一时间只统计一次（上游每个请求在缓存过期时各查一次库，定制版和排行榜一样合并成一次）；过期后先按旧的用量排（最多再用 5 分钟），后台重新统计。关掉「合并模型变体」时按上游的规则逐个模型排序。

**在哪设置：** 系统设置 → 模型 → 模型广场显示（点「保存」时一次提交，全部生效或全部不生效）：
- 「合并模型变体」开关（默认开），关掉即恢复成每个模型名一张卡（下面两个合并开关随之失效）；
- 「合并版本号写法」（默认开）：上面说的 `-`/`.`、大小写、`厂商/` 前缀；
- 「合并带日期的快照」（默认开）：上面的日期表。关掉后带日期的名称不再并入不带日期的那张卡，紧挨在日期前面的版本号也不再合并写法：`claude-opus-4-5-20251101` 和 `claude-opus-4.5-20251101` 会是两张卡；搜索不受影响，搜 `claude-opus-4.5` 仍能找到 `claude-opus-4-5-20251101`；
- 「左侧筛选栏」：五个筛选项各一个开关；
- 「合并的基础模型」：见下；
- 「变体后缀规则」：从模型名末尾去掉哪些后缀算作变体，以及显示名和说明。默认规则：

| 后缀 | 显示名 | 说明 |
|---|---|---|
| `-thinking` | thinking | |
| `-thinking-minimal / -low / -medium / -high / -xhigh / -max` | thinking-minimal … thinking-max | |
| `-nothinking` | nothinking | 会思考，但不返回思考内容 |
| `-128` | 128 | 思考预算 128（最低思考强度） |

规则从名称末尾按「最长匹配」逐层去除，可以叠加，例如 `-128-nothinking` 显示为「128 · nothinking」；和日期也能叠加，`claude-opus-4-5-20251101-thinking` 显示为「20251101 · thinking」。规则顺序就是变体的显示顺序。变体规则下方有「预览」框，输入一个模型名能看到它的基础模型、合并到哪张卡（「合并为」显示的是合并用的键，不一定是卡片标题：打开「合并版本号写法」时它是小写、版本号写成点、去掉 `厂商/` 前缀的写法，例如 `claude-opus-4-5-thinking` 显示 `claude-opus-4.5`）、线路和变体名；预览不处理 `-latest`（它是否并入要看同页有没有对应的模型）。

**合并的基础模型（按模型名指定）：** 同页「合并的基础模型」里每行填一个基础模型（不带 `[...]` 线路标签），例如 `gemini-4-argon`。之后名称是「基础模型 + `-` + 任意内容」的模型都会并进这张卡，`-` 后面的部分直接作为变体名：
- `[按次]gemini-4-argon-low`、`[按量]gemini-4-argon-medium` → 卡片 `gemini-4-argon`，线路「按次」「按量」，变体 `low`、`medium`；
- 后面还能叠加上表的规则：`gemini-4-argon-medium-nothinking` 显示为「medium · nothinking」；
- 多个基础模型都匹配时取最长的（同时填 `gemini-4` 和 `gemini-4-argon`，`gemini-4-argon-low` 归 `gemini-4-argon`）；`gemini-4-argonx` 这种只是字母相同的不会被并入 `gemini-4-argon`；
- 打开「合并版本号写法」时，基础模型也按同样规则比较：填 `claude-opus-4-5` 会并入 `claude-opus-4.5-thinking-max` 和 `claude-opus-4-5-20251101`（后者这种写法相同的快照，两个合并开关怎么组合都会并入）；基础模型不会截断版本号：填 `claude-opus-4` 只并入 `claude-opus-4` 和它的快照 `claude-opus-4-20250514`，不会吞掉 `claude-opus-4-1`、`claude-opus-4-5-20251101` 这些新版本，填 `claude-sonnet-4` 也不会吞掉 `claude-sonnet-4-5`；关掉「合并版本号写法」时基础模型按原样比较（填 `claude-opus-4` 会并入 `claude-opus-4-1` 等所有 `claude-opus-4-` 开头的模型）；
- 变体顺序：标准在前，接着是只带上表规则后缀的变体（如 nothinking，按规则顺序），然后 minimal / low / medium / high / xhigh / max，其他变体名按字母排，最后是 latest 和日期快照（新的在前）。

适合只想合并个别模型、又不想加全局 `-low / -high` 规则（会误伤 `gpt-5.1-codex-max` 这类模型）的情况，也适合自动规则合并不了的写法（Fireworks 的 `llama-v3p1`、Azure 的 `gpt-35-turbo`、`mistral-medium-3` 与 `mistral-medium-2604` 这类别名）。名称和版本号之间的 `-`（`llama-3.3-70b` 与 `llama3.3-70b`）基础模型也合并不了。

**注意：** 默认规则里**没有**单独的 `-low / -high / -max` 等后缀，因为它们会把本来不同的模型（如 `gpt-5.1-codex-max`、`qwen-max`）误归为变体；需要的话可以在设置里自己加。没有任何规则时，同一个模型不同线路（`[按次]x`、`[按量]x`）仍会合并到一张卡；要完全不合并，请关掉开关。

**分组与价格：**
- 名称不带 `[...]` 的模型，线路名显示它所在的**分组**（如 `Anthropic`），不再显示「默认」；若该分组名正好也是同卡里另一条线路的标签（如 `x` 在分组「按量」、同时还有 `[按量]x`），显示为「默认 · 按量」以免两条同名。
- 同一个模型在多个分组、且各分组算出来的价格不同（分组倍率不同）时，按分组分别列出价格：卡片线路标签、展开面板、表格的价格/缓存列、单模型卡片的「分组定价」都会这样显示。各分组价格相同（含免费、特殊计费表达式）时只显示一份；侧栏选中某个分组时只显示该分组的价格。

**供应商重复：** 旧版本在读取定价时会自动创建供应商，并发时可能建出多条同名记录（侧栏里同一个供应商出现好几次）。现在定价接口会按名称合并，侧栏只显示一次。数据库里的重复记录可以在 控制台 → 模型 → 供应商（`/models/vendors`）里勾选同名供应商后点「合并供应商」彻底清理（可选，不清理也不影响显示）。

---

## 十五、按模型限流（单个模型的请求次数限制）

**在哪设置：** 系统设置 → 安全与限制 → 速率限制，「基于分组的速率限制」下面的「基于模型的速率限制」。点「添加模型」填写：

| 项 | 说明 |
|---|---|
| 匹配方式 | **完全匹配**（默认）：规则名就是模型名，见下一行。**前缀匹配**：名称以规则名开头的模型都算，例如 `[按次]` 匹配 `[按次]claude-opus-4-6`、`[按次]gpt-5` 等这条线路的所有模型。**后缀匹配**：名称以规则名结尾的模型都算，例如 `-thinking`。前缀/后缀看三个名字，对上一个就算：用户请求里写的名字、去掉 `@` 修饰符后的名字、基础模型名（和完全匹配规则用的同一个：去掉 `@` 修饰符，以及 Claude/Gemini 的 `-thinking`、OpenAI 的 `-high` 这类后缀）。所以 `[按次]claude-opus-4-6@effort:high` 也算 `[按次]` 的，`claude-opus-4-6-thinking` 和 `claude-opus-4-6-thinking@effort:high` 都算 `-thinking` 的。后缀规则只看名字：`claude-opus-4-6@effort:high` 虽然也开了思考，但名字里没有 `-thinking`，不算 `-thinking` 的。规则名里不支持 `*` 通配符，用匹配方式来选：前缀末尾或后缀开头带 `*`（如 `[按次]*`、`*-thinking`，也就是表格里显示的样子）保存时会报错 |
| 计数方式 | 只有前缀/后缀规则有。**每个模型各自计数**（默认）：规则相当于给每个匹配到的模型各配了一条同样的规则，`[按次]a` 用完了不影响 `[按次]b`。同一个模型按基础模型名计数（和完全匹配规则一样）：带 `@` 修饰符的写法总是算同一个模型，如 `[按次]claude-opus-4-6@effort:high` 算 `[按次]claude-opus-4-6`；Claude/Gemini 的 `-thinking`、OpenAI 的 `-high` 这类后缀只有名字不带 `[...]` 线路标签时才合并，如 `claude-opus-4-6-thinking` 算 `claude-opus-4-6`，而 `[按次]claude-opus-4-6-thinking` 是单独的一个模型，单独计数。**所有匹配的模型合计**：这个用户调用所有匹配到的模型加起来共用这一条限制 |
| 模型名称 / 前缀 / 后缀 | 前缀/后缀匹配时这一栏叫「前缀」「后缀」，填规则名，如 `[按次]`、`-thinking`。完全匹配时填用户请求里写的模型名（模型映射之前的名字）。开头的 `[...]` 线路标签也是名字的一部分：`[按次]claude-opus-4-6` 和 `claude-opus-4-6` 是两条不同的规则。带 `@` 修饰符或 `-thinking`、`-high` 这类后缀的写法（如 `gpt-4o@temperature:1`、`claude-opus-4-6-thinking`）走的是同一个模型的渠道，所以也算进这个模型的规则；除非给这个写法单独配了规则，那就只算它自己的 |
| 时间窗口（分钟） | 1 到 1440（一天），每条规则可以和全局的「限制周期」不同 |
| 最大请求数（包括失败） | 窗口内**每个用户**最多请求多少次，失败的请求也算。填 0 = 不限 |
| 最大成功数 | 窗口内**每个用户**最多成功多少次，失败的请求不算。填 0 = 不限 |

也可以点「JSON 模式」直接编辑，格式：

```json
{
  "[按次]claude-opus-4-6": {"duration_minutes": 1, "total_count": 5, "success_count": 0},
  "gpt-image-1": {"duration_minutes": 1440, "total_count": 0, "success_count": 20},
  "[按次]": {"duration_minutes": 1, "total_count": 8, "success_count": 8, "match": "prefix", "shared": false},
  "-thinking": {"duration_minutes": 60, "total_count": 100, "success_count": 0, "match": "suffix", "shared": true}
}
```

- `match`：`"exact"`（不写也是完全匹配）、`"prefix"`（前缀）或 `"suffix"`（后缀），区分大小写；
- `shared`：只对前缀/后缀规则有效，`false`（不写也是）= 每个模型各自计数，`true` = 所有匹配的模型合计；完全匹配的规则不能写 `true`（保存时会报错）。

改完点「保存速率限制」（只保存改过的项）。最多 1000 条规则，两个次数都是 0 到 100,000,000。同一个名字只能有一条规则，不管是哪种匹配方式。

**升级说明：** 以前配的规则都没有 `match`，升级后照旧是完全匹配，计数也接着算，不用改。比如以前配了 `"[按次]": {...}` 想限制整条线路却没生效，就是因为它是完全匹配（只匹配名字正好叫 `[按次]` 的模型）：编辑这条规则，把匹配方式改成「前缀匹配」即可，次数设置保持不变（编辑框里输入一个只有 `[...]` 的名字时也会提示）。

**怎么生效：**
- 只在打开「启用速率限制」开关时生效；
- **每个用户单独计数**：A 用户用完了不影响 B 用户，同一用户调用其它模型也不受影响（「所有匹配的模型合计」的前缀/后缀规则除外，它管的那些模型合计）；
- 一个请求可能同时匹配几条规则：完全匹配的那条（按上面的顺序找到的第一条）加上所有匹配的前缀/后缀规则。**这些规则都生效**，各按各的时间窗口和次数计数，先检查完全匹配规则，再按规则名排序检查前缀/后缀规则，哪条先用完就被哪条拦下，所以**最严格的先拦**。例如 `[按次]` 前缀规则「1 分钟 8 次」、`[按次]claude-opus-4-6` 完全匹配规则「1 分钟 3 次」：这个模型每分钟最多 3 次，`[按次]` 线路的其它模型每个最多 8 次（各自计数时）；被后面的规则拦下的请求和失败请求一样，计入前面已经检查过的规则的总请求数，但不算成功数；
- 和全局/分组限制**同时生效**，两边都没超才放行，所以**更严格的那个先拦**。例如分组限制「1 分钟 100 次」、`gpt-4o` 规则「1 分钟 10 次」：这个用户 1 分钟内最多调 10 次 `gpt-4o`，所有模型加起来最多 100 次；被模型规则拦下的请求和失败请求一样，计入全局/分组的总请求数；
- 超限返回 HTTP 429，提示写明模型和规则，例如「模型 gpt-4o 已达到请求数限制：1 分钟内最多请求 10 次，包括失败次数」；前缀/后缀规则写成 `[按次]*`、`*-thinking` 的样子，例如「模型 [按次]gpt-5 已达到规则 [按次]* 的请求数限制：1 分钟内最多请求 8 次，包括失败次数」，合计计数的规则会注明「该规则匹配的所有模型合计」；
- Responses WebSocket（`/v1/responses` 长连接）里每个 `response.create` 按它请求的模型单独计数；因为连接已锁定到别的模型、或令牌不允许这个模型而被拒绝的请求不算（和 HTTP 一样，HTTP 上这类请求在选渠道时就被拒了）。

**例子：**
- `[按次]claude-opus-4-6` 每人每分钟最多 5 次：时间窗口 1，最大请求数 5，最大成功数 0；
- `gpt-image-1` 每人每天最多成功出图 20 次，失败不算：时间窗口 1440，最大请求数 0，最大成功数 20；
- 某模型每人每小时最多请求 200 次、其中最多成功 100 次：时间窗口 60，最大请求数 200，最大成功数 100；
- `[按次]` 线路的每个模型每人每分钟最多 8 次、最多成功 8 次：匹配方式「前缀匹配」，规则名 `[按次]`，计数方式「每个模型各自计数」，时间窗口 1，最大请求数 8，最大成功数 8；
- `[按次]` 线路所有模型加起来每人每分钟最多 8 次：同上，计数方式改成「所有匹配的模型合计」。

**注意：**
- 开了 Redis 时多个节点共用计数，计数的键在规则的时间窗口内没有请求就会自动过期，删掉的规则不会一直占着 Redis；没开 Redis 时每个节点各自计数（和全局限流一样）；
- 没开 Redis 时修改某条规则的时间窗口，这条规则的计数会从 0 重新开始；
- 改一条规则的匹配方式或计数方式，它的计数也会从 0 重新开始（不同方式的计数是分开存的）。

---

## 十六、签到与邀请奖励：付费翻倍、邀请充值门槛、奖励过期

**在哪设置：**
- 签到：系统设置 → 计费 →「签到奖励」（打开「启用签到功能」后才显示下面这些项）；
- 邀请：系统设置 → 计费 →「额度设置」，在「邀请者奖励」「受邀者奖励」下面。

下表里的「额度」都是内部额度单位（和「新用户额度」同一个单位，默认 500000 = $1），输入框下面会显示换算后的金额。

| 设置项 | 选项键 | 默认值 | 取值 | 含义 |
|---|---|---|---|---|
| 付费用户充值门槛 | `checkin_setting.paid_threshold_quota` | 1000000（$2） | 0 ～ 9007199254740991 | 累计充值达到这个额度的用户算付费用户；`0` = 只要充值过就算 |
| 付费用户奖励倍率 | `checkin_setting.paid_multiplier` | 2 | 1 ～ 100，最多两位小数（如 1.5、1.25） | 付费用户的签到奖励 = 随机额度 × 倍率，向下取整；`1` = 和免费用户一样 |
| 免费用户奖励有效期（天） | `checkin_setting.free_expire_days` | 30 | 0 ～ 3650 | `0` = 永不过期 |
| 付费用户奖励有效期（天） | `checkin_setting.paid_expire_days` | 30 | 0 ～ 3650 | `0` = 永不过期 |
| 只有不使用才过期（签到） | `checkin_setting.expire_only_when_unused` | 关 | 开 / 关 | 见下文 |
| 邀请奖励充值门槛 | `InviteRechargeThresholdQuota` | 0 | 0 ～ 9007199254740991 | 受邀者累计充值达到这个额度后，才同时发放邀请者和受邀者的奖励；`0` = 注册时立即发放（和以前一样） |
| 邀请奖励有效期（天） | `InviteRewardExpireDays` | 30 | 0 ～ 3650 | 邀请者奖励和受邀者奖励的有效期；`0` = 永不过期 |
| 邀请奖励只有不使用才过期 | `InviteRewardExpireOnlyWhenUnused` | 关 | 开 / 关 | 见下文 |
| 邀请者奖励 | `QuotaForInviter` | 250000（$0.5） | ≥ 0 | 见「升级说明」；邀请额度不足 1 个单位时可以一次全部转移，见下文 |

超出取值范围的保存会被拒绝并提示原因。

**付费用户怎么算：** 累计充值 = 所有**成功**的在线充值订单（易支付、Stripe、Creem、Waffo、Waffo Pancake，以及管理员在充值记录里手动「补单」的订单）按到账额度计算，再加上用过的兑换码额度（兑换码被删除了也算）。**不算**：订阅套餐的购买（包括用余额买套餐）、后台手动加减额度、签到和邀请奖励、邀请额度转移、请求退款。每次签到时按当时的累计充值判断，充值后下一次签到就生效。

和「分组准入」（第八节）的累计充值有两点不同：这里按**到账额度**算（Stripe 订单按支付金额 × 每单位额度，Creem 订单按订单额度，其它按充值数量 × 每单位额度，和充值到账时的算法一样），历史订单按**当前**的「每单位额度」折算；兑换码总是计入，不受分组准入里「兑换码计入充值」开关影响。充值活动（第三十一节）赠送的额度不计入；用了活动折扣的订单按充值数量 × 每单位额度计入（折扣因已用过等原因没有生效、按实付折算到账的订单也一样）。

**签到奖励：** 免费用户拿到「最小～最大签到额度」之间的随机额度；付费用户拿到随机额度 × 倍率（向下取整，不会少于随机额度）。签到日历里记录的是实际到账的额度。

**邀请充值门槛：**
- 门槛为 0：和以前一样，注册时立即发放两份奖励；
- 门槛大于 0：注册时只记下这次邀请（奖励金额按**注册时**的「邀请者奖励」「受邀者奖励」设置记下），受邀者**累计充值第一次达到门槛**时，两份奖励一起发放，只发一次。检查时机：受邀者每次充值成功后、受邀者签到时；管理员调低门槛或重新确认合规条款后，主节点在约 1 分钟内补发所有已达标的邀请（在从节点上保存的设置，主节点要等设置同步，最多再晚 `SYNC_FREQUENCY` 秒）；
- 「推荐计划」里的「邀请」人数在注册时就加 1（和以前一样），奖励要等达标后才到账；
- 只有在「支付网关」里确认了合规条款时才会**记录和发放**邀请奖励：未确认期间注册的邀请不会被记录（「邀请」人数也不加），之后确认也**不会补发**；已经记录但还在等待的邀请（门槛还没达到，或记录后又取消了合规确认），重新确认后由主节点在约 1 分钟内补发，或在受邀者下次充值、签到时发放；
- 有效期从**发放**时开始算，用的是发放时的「邀请奖励有效期」。

**奖励过期规则：**
- 有效期大于 0 的签到奖励、受邀者奖励、邀请者奖励会被记录为「限期奖励」，有效期为 0 的奖励就是普通余额，永不过期；
- 钱包里的限期奖励（签到奖励、受邀者奖励）**优先被消费**，按「发放时间 + N 天」先到期的先用（不管「只有不使用才过期」开没开，消费顺序都一样，所以切换开关不会把已经发生的消费挪到别的奖励上）；只有走**钱包**扣费的消费才算（API 请求扣钱包、订阅额度用完后转扣钱包、用余额购买订阅套餐都算）；订阅额度内的消费、免费分组的请求不算；
- 过期时只扣掉**还没用完**的部分，扣到 0 为止，**不会扣到充值的钱**：例如 A 充值 $2、签到得到 $0.02 的奖励，期间从钱包花了 $0.012（先用的是奖励），到期时只扣剩下的 $0.008，余额正好回到充值的 $2；如果期间花了 $0.05，奖励已经用完，到期时什么也不扣；
- 邀请者奖励在「推荐计划」的邀请额度里，转移到余额时**优先转移限期奖励**（按「发放时间 + N 天」先到期的先转），转到余额后就是普通余额，永不过期；到期时从邀请额度里扣掉还没转移的部分；
- **转移数量：** 每次至少转移 1 个单位（`QuotaPerUnit`，默认 $1，和以前一样），**或者一次转出全部邀请额度**：邀请额度不足 1 个单位时只能全部转出，不能只转一部分（接口返回「邀请额度不足 … 时只能全部转移」）。所以新装默认的 $0.5 邀请者奖励即使只有一份，也能在过期前转到余额；
- 过期在截止时间后约 1～2 分钟发生（开了批量更新时再加 3 × `BATCH_UPDATE_INTERVAL` 秒，本仓库的 `deploy/docker-compose.yml` 是 30 秒，也就是约 2.5～3.5 分钟）；
- 每发放、过期一份奖励，用户的使用日志（系统类型）里都有一条记录，例如「用户签到（付费用户 ×2），获得额度 $0.02，将于 2026-11-23 10:05 过期」「签到奖励 $0.02 已过期，扣除未使用额度 $0.008」。

**「只有不使用才过期」开关（签到、邀请各一个）：**
- 关（默认）：从发放时起满 N 天就过期，不管用没用；
- 开：N 天内**一次都没有使用**才过期，**每使用一次都重新计算 N 天**。页面上显示「N 天内未使用将过期」和「当前到期时间」；
- 什么算使用：签到奖励和受邀者奖励——这个用户任何一次钱包扣费（同上，订阅额度内的消费和退款不算；预扣后又全部退回的请求也算用过一次）；邀请者奖励——把邀请额度转移到余额；
- 一次使用会把这个用户所有同类限期奖励的期限一起往后延；
- 切换开关对**已经发放的奖励**同样生效（下一分钟起）：关 → 开，最近用过的奖励期限按最后一次使用重新计算（只会变长，不会变短）；开 → 关，已经超过「发放时间 + N 天」的奖励在下一分钟过期，哪怕最近刚用过；来回切换不会多扣，因为消费顺序始终按「发放时间 + N 天」（见上文），只有到期时间跟着开关变。

**用户那边看到什么：**
- 个人中心 →「每日签到」：说明里写明付费用户的门槛和倍率、奖励多少天后过期（或 N 天内未使用将过期）；签到成功后显示到账额度、「付费用户 ×2」标记和当前到期时间（永不过期时显示「永不过期」）；
- 钱包 →「限期奖励」：每一份还有剩余的奖励一行，**按使用顺序排列（排在最上面的先用，和「只有不使用才过期」开没开无关）**，显示来源、剩余 / 总额和当前到期时间；右上角「未使用的奖励」是所有限期奖励的合计；最多列出 100 份，超过时列表下面注明「只列出了前 100 份，共 N 份奖励」；没有限期奖励时显示空状态，所有奖励都设成永不过期且没有剩余奖励时不显示这张卡片；
- 钱包 →「推荐计划」：还在等待发放的邀请者奖励份数（只算会给邀请者发奖励的邀请；受邀者账号已删除的不算，这样的奖励永远不会发放，主节点也不再反复检查；有门槛时说明要等受邀者充值达到门槛）、自己作为受邀者还没发放的奖励和门槛、限期的邀请者奖励；转移弹窗里提示「优先转移会过期的奖励」，邀请额度不足 1 个单位时弹窗直接填好全部额度（不能修改）并说明只能全部转出；
- 钱包 →「限期奖励」超过 5 份时只显示最先使用的 5 份，点「显示全部」展开。

**精度说明：**
- **直接写库和批量更新（`BATCH_UPDATE_ENABLED=true`，本仓库的 compose 默认开启）两种模式下一样：** 过期扣除的额度不会超过真正没用完的奖励，充值的钱一分不会被扣。前提是各节点的系统时间误差在 10 秒以内（开 NTP 自动校时）；
- **跨过结算的退款：** 发放签到/邀请奖励、过期检查时会先结算之前的钱包消费，这时还没结束的请求（已经预扣）也会被算成「用了奖励」。系统只记住**最近一次**结算：请求在这次结算之后失败退款时，退款先抵这次结算里用充值的钱付的部分，剩下的还给这次结算用掉的奖励（已用完但还没到期的奖励会重新变成有效）；批量更新模式下退款在写库时按同样的规则处理。请求挂着期间**又发生了一次结算**（例如第二天又签到、这个用户的任何一份奖励（包括邀请额度里的）到了过期检查、发放受邀者奖励），之前那次结算算进去的部分就只能按普通余额退回，那份奖励不再还回去（见下一条）；
- **对用户有利的偏差（用户多留了一些奖励，充值的钱不会多扣）：**
  - Midjourney 的失败退款、升级前提交的异步任务的退款记为普通余额；
  - 一个请求挂着期间发生了两次及以上的结算（见上一条），被它占用的奖励留作普通余额。异步任务可能挂好几分钟，一个预扣额度覆盖所有奖励的失败任务可以一次留下所有奖励；
  - 一个请求在结算**之后 10 秒内**开始、之后退款：各节点的时钟可能差 10 秒，系统分不清它是在结算之前还是之后扣的费，只能按「之前」处理，退款先抵这次结算里用充值的钱付的部分（也就是上一次结算以来用自己余额付的全部消费，通常比奖励大得多），所以最多会留下「退款额」和「这部分」中较小的那么多奖励。签到就是用户自己触发的结算，**不需要掐时间**：签到后马上发一个会失败的请求（画图、异步任务总是预扣），这份签到奖励就不会过期；用自己余额消费过的用户每天这样做，几乎每份签到奖励都能留下来；
  - 过期检查正好结算到一个还没结束的请求、奖励随即过期，这个请求之后退款时，被它占用的那部分奖励不再扣回；
  - 截止时间到过期检查处理完之间（几分钟内）的使用仍会先用掉奖励；
  - 批量更新模式下，签到、发放受邀者奖励时会先把这个用户在**本节点**暂存的消费写库再结算；其它节点上还没写库的消费（最多 `BATCH_UPDATE_INTERVAL` 秒，compose 里是 30 秒）之后才写库，可能被算到新奖励上；
  - 过期扣除不超过当时的余额，余额不足（或为负）时少扣或不扣。

  这些偏差只涉及已经发放的免费奖励，最坏情况就是这部分奖励不过期（和以前没有过期功能时一样）。退款只能按时间判断先后，要完全消除需要按扣费的实际先后顺序匹配退款，现在的实现做不到；如果不能接受「有意这样操作的用户能留下签到奖励」，可以把签到奖励有效期设成 0（永不过期）或调低签到额度；
- 「只有不使用才过期」开着时，使用时间在批量模式下按写库时间算（最多晚 `BATCH_UPDATE_INTERVAL` 秒）；过期检查按主节点的 `BATCH_UPDATE_INTERVAL` 留了余量，不会因为写库延迟把 N 天内用过的奖励提前判过期，所以所有节点的 `BATCH_UPDATE_INTERVAL` 要设成一样。

**升级说明：**
- 升级前的余额、邀请额度**永不过期**，只有升级后发放、有效期大于 0 的奖励才会过期；不需要补数据，累计充值直接从历史充值记录算；
- 数据库变化：`users` 表加 6 列，MySQL 和 PostgreSQL 上用**一条** `ALTER TABLE` 一次加完（MySQL 5.7 和 PostgreSQL 11 以下会因此重建一次 `users` 表，PostgreSQL 11 以下重建期间锁表，用户多时第一次启动会慢一些，建议在低峰期升级、升级前照第二节备份）；新增 `bonus_grants`、`invite_rewards` 两张表；`redemptions.used_user_id` 加索引；
- 升级后又回滚到旧版本、再升级回来之前，照第四节「回滚」的说明先关掉还没过期的限期奖励；
- `QuotaForInviter`（邀请者奖励）：默认改为 250000（$0.5）。以前没在后台保存过这一项的站点，升级后就按 $0.5 发；**保存过的站点保持原来保存的值**（包括保存过 0 的），想改成 $0.5 的话在「额度设置」里自己改；
- 过期检查和补发邀请奖励只在主节点运行（没有设置 `NODE_TYPE=slave` 的节点），开多个主节点也不会重复扣。

**排查：**
- 服务器日志关键字：`奖励过期任务`（英文 `bonus expiry task`）、`处理用户 … 的奖励过期失败`、`发放用户 … 的邀请奖励失败`、`重新检查待发放的邀请奖励失败`；
- 某用户当前的限期奖励（MySQL；PostgreSQL 把 `FROM_UNIXTIME(x)` 换成 `to_timestamp(x)`）：

```sql
SELECT id, source, pool, amount, remaining, status,
       FROM_UNIXTIME(created_at) AS created, FROM_UNIXTIME(expires_at) AS fixed_deadline,
       FROM_UNIXTIME(check_at) AS next_check, deducted_quota
FROM bonus_grants WHERE user_id = <用户ID> ORDER BY id DESC LIMIT 50;
```

`source`：`checkin_free` 签到奖励、`checkin_paid` 付费签到奖励、`invitee` 受邀者奖励、`inviter` 邀请者奖励；`pool`：`wallet` 钱包、`aff` 邀请额度；`status`：`active` 有效、`used` 已用完、`expired` 已过期（`deducted_quota` 是过期时实际扣掉的额度）。表里的 `remaining` 只在发放新奖励和过期检查时结算，钱包页面显示的剩余已经把之后的消费算进去，两者不一样是正常的。

- 还在等充值门槛的邀请：

```sql
SELECT id, inviter_id, invitee_id, inviter_quota, invitee_quota, status,
       FROM_UNIXTIME(created_at) AS registered, FROM_UNIXTIME(granted_at) AS granted
FROM invite_rewards WHERE status = 'pending' ORDER BY id DESC LIMIT 50;
```

受邀者已经达到门槛但还是 `pending`：先确认「支付网关」里的合规条款已确认，再看服务器日志里有没有「发放用户 … 的邀请奖励失败」；重启主节点会在启动后一分钟内重新检查所有待发放的邀请。

---

## 十七、副管理员（不能查看任何充值信息的管理员）

**是什么：** 副管理员也是管理员（数据库里 `users.role` 仍是 10），普通管理员能做的事它都能做，唯独看不到、也不能操作任何充值信息。管理员（含副管理员）现在能进系统设置、插件、运维和模型审计，兑换码和支付网关仍然只有超级管理员（root）能用，见第二十八节。

**副管理员能做的（和管理员一样）：**
- 渠道、模型、分组、令牌、部署等管理，包括查看和刷新上游渠道余额；
- 用户：查看余额（剩余额度），编辑（用户名、显示名、分组、备注）、禁用、启用、删除普通用户，清除普通用户的登录绑定，添加普通用户（新用户赠送额度照常发放）；
- 使用日志（消费、错误、系统等记录）、自己的数据看板、绘图与任务记录。使用日志上方的全站总计、全部用户的看板，以及每个渠道、用户和模型用了多少，管理员和副管理员默认都看不到（见第五十一节）；
- 审计日志（管理员默认可以看，root 可以在权限表里取消），充值相关的记录除外；
- 系统设置：「计费与支付」以外的各节都能看能改；「计费与支付」各节（额度、货币与显示、模型定价、分组价格、分组准入、分组计费、签到奖励）能看不能保存，「支付网关」看不到；
- 插件、请求处理、模型审计、系统信息、性能和系统任务（清理历史日志除外）；
- 自己的钱包：充值、兑换、购买订阅、查看自己的订单和自己的充值日志，和普通用户一样。

**副管理员看不到、做不了的（菜单和按钮隐藏，直接调接口返回 403）：**
- 「兑换码」页面：查看、生成、修改、删除兑换码；
- 「订阅」页面：查看和编辑套餐，给用户绑定、重置、作废、删除订阅；用户列表里的「管理订阅」；
- 所有用户的充值订单和「补单」（钱包 →「订单历史」里只有自己的订单，也没有补单按钮）；
- 「调整额度」（给用户加额度、减额度、改余额）；
- 使用日志里的「充值」「管理」两类记录：类型筛选里没有这两项，「全部」里也不显示（包括它自己的充值记录，要看自己的切到「仅自己」），导出同样不含；
- 审计日志里充值相关的记录：加减额度、补单、兑换码、订阅管理、充值和支付接口的访问记录；
- 用户列表和用户详情里的 Stripe 客户 ID；
- 重置其他用户的密码、两步验证（2FA）和 Passkey，更改其他用户的邮箱：之后就能用这个账号登录，看到这个用户自己的充值订单和充值日志。编辑用户时没有「密码」一栏，操作菜单里没有「重置 Passkey」「重置 2FA」；用户忘了密码或丢了验证器时请管理员或 root 处理。root 在权限表里取消了「充值与订阅管理」查看权限的管理员同样不能重置。副管理员添加用户时设的初始密码它自己知道，请让用户登录后修改；
- 访问令牌里的「充值与订阅管理」「兑换码」「支付网关」权限：创建令牌时不再提供；以前作为管理员创建的令牌即使带着这些权限，调用这些接口也是 403；
- 保存「计费与支付」各节的设置（加赠额度、改价格、改分组倍率等，接口返回 403），以及「清理历史日志」（会删除充值日志）。

**怎么设置（只有 root 能操作，每一步都要二次验证（30 分钟内验证过就不再问，见第三十三节），并写入审计日志）：**
- 新建：「用户」页 →「添加用户」，角色选「副管理员」；
- 普通用户或管理员改成副管理员：用户列表该行的操作菜单 →「设为副管理员」。普通用户从副管理员的默认权限开始，这个 ID 上遗留的单独权限记录一起清掉（和「提升」一样）；管理员保留 root 单独调整过的非充值权限，充值权限去掉；
- 副管理员改回管理员：操作菜单 →「设为管理员」（恢复管理员的全部充值权限）；
- 降为普通用户：操作菜单 →「降级」，副管理员身份一起去掉；
- 「设为副管理员」「设为管理员」「提升」「降级」都会让该用户所有登录会话立即失效，需要重新登录；
- 用户列表的角色一栏显示「副管理员」，角色筛选里可以单独筛「副管理员」；筛「管理员」时不含副管理员；
- 编辑副管理员时，权限表里没有「充值与订阅管理」「兑换码」两行，其它权限照常可以调整；即使通过接口给副管理员勾上充值权限也会被拒绝（「副管理员不能拥有充值权限」），需要看充值信息就改回管理员；
- root 也可以只在某个管理员的权限表里取消「充值与订阅管理」「兑换码」，这个人仍显示为「管理员」；「永远看不到充值信息」的保证只对副管理员成立。

**升级说明：**
- 主节点每次启动时按代码里的默认值核对管理员角色的权限（`casbin_rule` 里 `role:admin` 的行），只改不一样的，root 单独给某个管理员调过的权限（`user:<ID>` 的行）不动。引入副管理员时管理员角色有「充值与订阅管理」「兑换码」；第二十八节之后管理员角色不再有「兑换码」，多了系统设置、插件、运维、模型审计等，详见第二十八节；`authz_roles` 多一行 `deputy`；
- 副管理员身份保存在 `casbin_rule` 表里（`ptype='g'`、`v0='user:<用户ID>'`、`v1='role:deputy'`）。每次判断充值权限都直接读库，设为或取消副管理员后所有节点立即生效；
- 多节点部署：**先升级主节点**（没有设置 `NODE_TYPE=slave` 的节点），**再升级所有从节点，全部节点都换成新版本之后再创建副管理员**。原因：从节点先于主节点升级时，在主节点写入新的管理员权限之前，这个从节点上的管理员会暂时看不到充值信息（最多 `SYNC_FREQUENCY` 秒，偏安全）；还在跑旧版本的节点不认识副管理员，会把副管理员当成普通管理员。单节点部署（本仓库的 `deploy/docker-compose.yml`）升级时不受这一条影响，回滚见下一条；
- **回滚**：换回没有副管理员功能的旧版本之前，先在用户列表里把每个副管理员「设为管理员」或「降级」（用下面「排查」里的 SQL 列出副管理员）。旧版本不认识副管理员，会把他们当成完整的管理员：能看到所有充值订单、兑换码，能加减额度、看充值日志，单节点部署也一样。旧版本上的「降级」也不会去掉副管理员标记。回滚后再升级回来时，用同一条 SQL 查一遍：标记仍在的管理员重新按副管理员处理（只会更受限，想恢复完整管理员就「设为管理员」）；普通用户身上的标记不起作用，「提升」时会一起清掉，也可以直接删掉这一行（`DELETE FROM casbin_rule WHERE ptype = 'g' AND v0 = 'user:<用户ID>' AND v1 = 'role:deputy';`）；
- 访问令牌：「充值与订阅管理」「兑换码」的权限名不变（`billing:read`、`billing:write`、`redemption:read`、`redemption:write`），已有令牌继续可用；「邀请滥用预览」接口（`GET /api/user/invite_abuse/preview`）需要的令牌权限从「用户：查看」改成了「充值与订阅管理：查看」。

**排查：**
- 服务器日志关键字：`读取用户 … 的副管理员标记失败`（英文 `failed to read the deputy admin assignment of user`）。读不到标记时一律按「没有充值权限」处理（管理员也一样），数据库恢复后自动正常；
- 彻底删除用户时，这个用户的权限记录（单独勾选的权限和副管理员标记）和用户在同一个事务里删除；删不掉时整个删除失败、用户还在，可以重试。旧版本彻底删除用户时不删这些记录，而数据库可能把同一个 ID 再分给新账号（例如 MySQL 5.7 重启后），遗留的「允许」记录会让新账号多出权限（只有遗留的副管理员标记是让它更受限）。升级后可以查出所有带用户权限记录的 ID，对照用户列表，把已经不存在的用户的记录删掉：

```sql
SELECT DISTINCT v0 FROM casbin_rule WHERE v0 LIKE 'user:%';
DELETE FROM casbin_rule WHERE v0 = 'user:<已删除用户ID>';
```

- 查看哪些用户是副管理员：

```sql
SELECT v0 FROM casbin_rule WHERE ptype = 'g' AND v1 = 'role:deputy';
```

**另：邀请滥用封禁的人数阈值可以自己设。** 「邀请 ≥ 5 人且被邀请人都没充值 → 邀请人和被邀请人一起封禁」里的 5 是默认值，在 系统设置 →「身份验证」→「邀请滥用」→「邀请人数阈值」里可以改成 3、10 等（1～100000），保存后立即生效。管理员和副管理员不受这条规则影响。

**邀请滥用封禁不告诉用户原因：** 自动封禁时不再往被封账号的使用日志里写「账号已被自动禁用：您邀请了 N 人，且均没有充值。」这类记录，用户在自己的审计日志（`GET /api/audit/self`）里也看不到这次封禁；被封的账号登录时仍只看到通用的「用户名或密码错误，或用户已被封禁」一类提示。管理员照旧能看到原因：审计日志里的「因邀请滥用被自动禁用」（含邀请人 ID 和人数），以及用户管理里状态旁边的提示。

- 旧版本写过的这类记录，主节点每次启动时在后台从 `logs` 表删除（按 `invite_abuse_bans` 里的用户查，不扫全表；日志用 ClickHouse 时每次启动按类型和文字在整张表里数一次，有匹配的才执行一次 `ALTER TABLE … DELETE`），有删除时服务器日志写「已从用户日志删除 N 条邀请滥用封禁提示」。只删这两种系统记录，其他日志、审计日志和封禁记录不动。**删除后不能恢复**，回滚也不会带回来；
- 多节点滚动升级时，还没升级的节点仍可能写入新的记录，全部升级后再重启一次主节点就会清掉；
- 没有表结构变化。回滚后旧版本会重新开始写这类记录。

## 十八、OpenAI 渠道内容审查（开启外部审查）与用户安全标识

**是什么：** 类型为 OpenAI（类型 1）的渠道可以打开「开启外部审查」。打开后，每次请求发往这个渠道的上游之前（包括重试到这个渠道的那一次），网关先做两道检查：
1. 本地关键词/正则规则（内置的防蒸馏规则 + 自己加的规则），命中直接拒绝，不调用 OpenAI；
2. 用这个渠道自己的 KEY、代理和请求头覆盖，调用 OpenAI 免费的审查模型 `omni-moderation-latest`（`{渠道 API 地址}/v1/moderations`），检查系统提示词、用户消息和最多 3 张用户图片。判定违规就拒绝。

被拒绝的请求：不转发、不重试到其他渠道、不计费（预扣的额度全部退回）、不会让渠道或 KEY 被自动禁用，在「使用日志」里记一条类型为「内容审查」的记录。唯一的例外是审查调用说明 KEY 或 OpenAI 账号不能用（见下面「审查失败时放行」一条）。用户只看到通用提示「请求未通过内容审查」（HTTP 400），看不到是哪个类别或哪条规则。**不会自动封禁用户**，屡次违规的用户请自己在日志里查。其他类型的渠道（Azure、自定义、Codex、Sub2API 等）没有这个开关，行为完全不变。

**怎么开：**
- 渠道 → 编辑 →「请求与响应」→「内容审查」卡片（只有 OpenAI 类型的渠道才有）。
- **先点「测试审查接口」**：用已保存的 API 地址、第一个启用的 KEY、代理和请求头覆盖发一段无害文本，显示是否可用、耗时和失败原因（见下面「排查」）。新建的渠道要先保存一次才能测试。测试不写日志、不占用 KEY 轮询。
- 打开「开启外部审查」时，如果这个渠道从没保存过内置规则，会自动勾上「误判风险较低」那一组内置规则（包括「输出你的完整推理过程」「show your chain of thought」这类直接索要思维链的说法）。每条内置规则点「查看规则」能看到正则；之后取消的规则不会再被自动勾回去。内置规则会跳过简单的否定说法，例如系统提示词里的「不要输出你的思维链」「Never reveal your chain of thought」不会触发。
- 「审查失败时放行」默认**关闭**：审查调用失败（超时、限流、API 地址不支持 `/v1/moderations` 等）时请求被拒绝，返回 503「内容审查暂不可用，请求未发送」，也不重试到其他渠道。打开后，这类请求不经审查直接发往上游，消费日志的详情里标「审查失败，已放行」，服务器日志打一条 WARN。
- 例外：关闭「审查失败时放行」时，如果审查调用返回 401、403 或 429 `insufficient_quota`（失败原因 `http_401`、`http_403`、`http_429_quota`，说明这个 KEY 或整个 OpenAI 账号不能用了），请求同样**不在这个渠道上发送**，但按「这个渠道的上游返回了这个错误」处理：自动禁用规则照常生效（状态码、关键词，多 KEY 渠道只禁用这一个 KEY），并按正常的重试规则重试（「重试次数」默认 0，即不重试）。重试和上游出错时一样按优先级选渠道，可能还是选到这个渠道和这个 KEY，例如它是唯一的或最低优先级的渠道，或者同一优先级里随机又选中它；多 KEY 渠道可能换到另一个 KEY。重试到的渠道按它自己的审查设置检查，没开审查的渠道会直接转发。每次这样的尝试在服务器日志里打一行 ERROR `channel error …`（见「看记录」）；在 compose 里设置了 `ERROR_LOG_ENABLED=true`（见第十三节，默认不开）时，使用日志里还会记一条错误记录，用户看到的是 503「内容审查暂不可用，请求未发送」，管理员在详情里能看到审查调用的状态码和（隐去 KEY 的）错误信息。只有这一个渠道、又没打开自动禁用时，一个请求会在这个 KEY 上失败「重试次数」+1 次，每次都打一行 ERROR，「不可用的密钥」里也列出这么多次。最后一次尝试就是这样失败的（重试次数用完、按重试规则不再重试，或已经没有可选的渠道，例如唯一的渠道刚被自动禁用）时，用户收到 503，整个请求只记一条「内容审查」记录，详情「内容审查」小节的「不可用的密钥」一行（接口字段 `key_failures`）列出每次这样失败的渠道、第几次尝试（与这个请求「重试链路」中的位置一致）、KEY 序号（从 1 开始，与渠道「多密钥管理」列表一致，只有多 KEY 渠道才有）和原因；重试到的渠道被它自己的审查拒绝时，用户收到那次拒绝（400 或 503），那条「内容审查」记录同样列出之前的「不可用的密钥」；重试到的渠道的上游自己返回错误时，用户收到的是那个渠道的错误，不记「内容审查」记录，之前的 KEY 级失败只留在服务器日志里（设置了 `ERROR_LOG_ENABLED=true` 时还有每次尝试的错误记录）。已经建立的 Responses WebSocket 连接锁定在一个渠道上，不能换渠道，这时只拒绝这一条请求，不禁用 KEY；客户端重连后的第一条请求会走上面的流程。
- 「仅拦截这些类别」：留空表示 OpenAI 判定违规就拒绝；选了类别后只有这些类别违规才拒绝。
- 「不检查图片」：默认每个请求最多检查 3 张用户图片（从最新的开始），打开后图片一律不检查。
- 「每次请求最多审查字数」：默认 10000 字（可设 1000～200000），按每段最多 2000 字切分；一小时内审查过的同样内容不再重复调用、也不占这个额度。OpenAI 按组织限制审查模型，所有 KEY 共用：免费和 Tier 1 大约每分钟 10000 tokens、500 次请求，Tier 2 是 20000 tokens，Tier 3 是 50000 tokens，以组织的 Limits 页面为准。一个汉字大约 1 个 token，英文大约 4 个字母 1 个 token，每张图片多一次请求。设得比 Tier 的每分钟额度还大，只要这一分钟内用满，审查调用就会失败（按上一条的设置拒绝或放行）。这个字数是**成本上限而不是安全保证**：用户可以故意发超长内容让一部分文本不被送审，详见「限制」。
- 「审查超时（秒）」：默认 10 秒，是一次发往本渠道前所有审查调用共用的时限。
- 「自定义规则」：关键词在文本中任意位置匹配，换行当作空格，所以关键词 `chain of thought` 也能匹配被折成两行的 `chain of` / `thought`；正则和内置规则不这样处理，换行仍算换行（正则要跨行请写 `\s`）。正则用 RE2 语法（不支持环视和反向引用），保存时校验。规则匹配的是规范化后的文本：全角字母和标点转为半角，弯引号 `‘’“”` 转为 `'` `"`，各种连字符和破折号（如 `‑` `–` `—`）转为 `-`，连续空白合并成一个，汉字（含中文标点）之间的空格和换行去掉（「别」「別」「勿」前面的空格保留，否定说法靠它识别）。因此「输出你的 完整推理过程」「你的思 维链」和 `don’t`、`chain‑of‑thought` 与不带空格、键盘直接输入的写法效果相同。发给 OpenAI 的文本不做这几步。正则请按规范化后的样子书写，例如写 `思维链!` 而不是 `思维链！`、写 `don't` 而不是 `don’t`、汉字之间不留空格；含全角字符、弯引号、特殊破折号、制表符、连续空格或汉字间空格、因此永远匹配不到的正则会被拒绝保存（`[！!]` 这种带半角备选的写法可以）。最多 100 条，其中正则最多 30 条。规则命中和 OpenAI 判定违规返回给用户的提示完全相同。

**看记录：**
- 使用日志 → 类型选「内容审查」，再按用户名筛选，就能找到屡次违规的用户。
- 详情（违规类别和分数、命中的规则、匹配到的文字（最多 64 字）、审查失败的原因）只有管理员和副管理员能看到；用户自己的日志只显示「内容审查未通过，已拒绝」等一句话和错误码。
- 通过审查的请求在消费日志详情里标「通过」，失败放行的标「审查失败，已放行」；有内容没送审（超出字数、图片超过 3 张、文件/音频等）时标「未完全审查」。
- 服务器日志关键字：`content moderation rejected`（中文日志 `内容审查拒绝了请求`，WARN）、`content moderation failed`（`内容审查失败`，WARN）。被拒绝请求的 `relay error:` 那一行是 INFO，不会触发按 ERROR 报警。KEY 或账号不能用时，每次尝试另有一行 ERROR `channel error (channel #…, status code: 401): status_code=401, content moderation call failed: …`（中文日志 `渠道请求出错 (渠道 #…，状态码 401): …`，后面的 `content moderation call failed` 不翻译），和上游返回错误时一样。日志里不会打印请求内容、规则正则、KEY 或地址。

**用户安全标识（「向 OpenAI 发送用户安全标识」）：**
- 和审查开关相互独立，也只对 OpenAI 类型的渠道有效。打开后，发往上游的 Chat Completions 和 Responses 请求里的 `safety_identifier` 一律换成网关按用户生成的标识（`u_` 加 32 位十六进制，同一用户永远相同，无法反推出用户是谁），客户端自己传的值会被覆盖（管理员自己配置的参数覆盖和请求处理插件规则例外，见限制 12）。OpenAI 据此只封禁违规的那个用户，而不是整个组织。
- 打开「透传请求体」时也生效：只改写 `safety_identifier` 这一个字段，其他字节原样转发。
- 打开后，「允许透传 safety_identifier」不再起作用。
- **请在 `deploy/.env` 里设置一次 `CRYPTO_SECRET`（例如 `openssl rand -hex 32` 生成），之后不要再改**，多节点设成一样的值。没有设置 `CRYPTO_SECRET` 时用登录签名密钥：设置了 `SESSION_SECRET` 就用它；没有设置时，「重启或更新后保持用户登录」开着（默认）就用数据库里保存的那把，重启后不变，但按第二十二节换登录签名密钥（让所有人退出登录）时会跟着换；只有开关关着、或启动时读不到保存的密钥时，才每次重启随机生成，发给 OpenAI 的标识也随之改变（服务器日志会提示一次）。改动 `CRYPTO_SECRET` 会让所有用户的标识变化，Redis 里的令牌缓存键也会换一批（无害）；改动前发出的任务结果（视频、图片）下载链接（`/v1/tasks/…/artifacts/…/content?access=…`、`/v1/videos/…/content?access=…`）也会失效（返回 404），客户端需要重新查询任务拿新链接；没有设置 `FINGERPRINT_DATA_KEY` 时，模型真伪审计保存的参考源 Key、题库和未完成的登记也由 `CRYPTO_SECRET` 派生的密钥加密，改动后都无法解密（见第三节表格里模型真伪审计那一行）。已经设置了 `SESSION_SECRET` 的部署可以让 `CRYPTO_SECRET` 留空，或设成与 `SESSION_SECRET` 相同的值，这样密钥不变（留空时模型真伪审计没有数据密钥，要用它就另外设置 `FINGERPRINT_DATA_KEY`）；两者都没设、开关又关着的部署每次重启本来就会让这些链接失效，设置后反而稳定。`deploy/docker-compose.yml` 已经透传这个变量，留空时行为和以前一样。
- 不覆盖的接口：Realtime、图片、旧版 Completions、Responses compact、任务插件。

**限制（请先读完再决定是否「审查失败时放行」）：**
1. 助手（assistant）历史、工具调用和工具结果（包括工具结果里的图片）、工具和函数定义、`response_format` 的 schema 和 Responses 的 `text.format`、`prediction` 都不检查，规则也不扫描它们。用户可以伪造一段 assistant 历史，或把「show your chain of thought」写进函数描述里。
2. 透传请求体的渠道：未知的顶层字段和未知类型的内容块原样转发，不检查；只差大小写的重复字段（例如同时有 `content` 和 `Content`）会被直接拒绝。Claude、Gemini 格式的请求在透传渠道上会原样发到 `/v1/chat/completions`，所以按 Chat Completions 请求体检查（Claude 的顶层 `system`、Gemini 的 `systemInstruction` 和 `contents` 也检查）。
3. 图片接口的输入图片（`/v1/images/edits` 的图片、上传文件）和 Sora 的 `input_reference` 不检查，只检查提示词。`/v1/tasks/sora` 和 `/v1/video/generations` 的表单里其他名字的上传文件也按原字段名转发给上游，同样不检查；名为 `prompt` 的文件除外，见限制 7。
4. 文件、音频、视频（`file`/`input_file`（包括以文件形式发送的纯文本文件）、`file_id`、`input_audio`、`video_url`、Claude 的 PDF 文档、渠道把请求转换成 Responses 时 Claude 的所有文档（包括纯文本文档，会以 `input_file` 转发）、Gemini 的 PDF/音频）以文件形式转发，网关不解析、审查模型也无法识别，不检查，计入「未完全审查」。Responses 的提示词模板只检查 `prompt.variables`，不检查保存在 OpenAI 的模板本身。
5. 超出字数：先送审系统/开发者提示词，但最多占一半字数；然后是**最新一条用户消息**；剩下的额度再给系统提示词的其余部分，最后是更早的用户消息（从新到旧）。长消息按 2000 字一段，从头尾交替取段；剩余字数不够一整段时，只送审这一段里剩余字数那么长的部分（从头部取的段送审它的开头，从尾部取的段送审它的结尾），把字数用满。超出的部分不送审，请求照常转发，记「未完全审查」。用长系统提示词或大量短系统消息已经挤不掉最新一条用户消息了（系统提示词在第一步最多占一半字数，也最多占 256 段候选里的一半），但仍有两个缺口：一条比字数上限还长的用户消息，它中间的部分不送审；更早的历史消息可能不送审。本地规则另有自己的扫描范围（最新用户消息 → 系统提示词 → 更早的用户消息，共 256 KB，每段 128 KB），不受这个字数影响。送审和规则扫描之前，网关先规范化文本，每个请求最多规范化约 4 MB 原文（重试到转发方式不同的渠道时另算一份）：重复的消息和只含空白的消息也计入，规范化后变长的（例如 NFKC 会把 `ﷺ` 展开成 18 个字）按变长后的大小计，但每条消息最多按约 1 MB 计（变长后超过 1 MB 的只保留首尾各约 512 KB）；所以一条接近 1 MB、全是 `ﷺ` 的消息实际要规范化约 11 MB 文字，最坏情况下每种转换方式要多花几秒 CPU。按「最新一条用户消息 → 系统提示词 → 更早的用户消息（从新到旧）」的顺序处理，超出的消息既不送审也不被本地规则扫描，审查模块也不保留它们的原文，记「未完全审查」。最新一条用户消息和第一段系统提示词总在这个范围内，正常请求碰不到这个上限。
6. 图片只检查最新的 3 张；更早的图片、超过 20 MB 的 data URL、既不是 http(s) 也不是 `data:image/…` 的地址不检查。远程图片地址检查的是 OpenAI 下载到的内容，如果对方服务器给 OpenAI 和给模型返回不同的图片，网关无法发现（远程图片的结果不跨请求缓存）。
7. Realtime（`/v1/realtime`）和 NovelAI 原生请求在开启审查的渠道上直接拒绝（「开启内容审查的渠道不支持此接口」），因为内容发出前无法检查。Sora 以外的任务插件提交的任务也一样，不论走插件自己的 `/v1/tasks/…` 还是 `/v1/videos` 等通用接口：rc.52 起多个任务插件可以声明同一种内置渠道类型，社区插件也能跑在 OpenAI 渠道上，而网关只知道 Sora 的文字在 `prompt` 里，别的插件可能从任何字段取文字发给上游。「内容审查」日志里的来源是「不支持审查」、原因是「请求类型」，不计费、不换渠道重试；没开审查的 OpenAI 渠道照常提交。Sora 的任务只送审字符串形式的 `prompt`：`prompt` 是数组、对象、数字或 true/false 时（`/v1/tasks/sora` 的表单里重复出现的 `prompt` 字段也会变成数组），Sora 插件会把它原样发给上游，兼容 OpenAI 的服务可能从里面取出文字，所以同样在发送前拒绝，`/v1/tasks/sora` 和 `/v1/videos` 都一样：用户看到「请求包含内容审查无法检查的内容，未发送」（HTTP 400），日志里的原因是「非文本提示词」（`non_text_prompt`），同样不计费、不换渠道重试。表单里除了文字的 `prompt`，又上传了一个名为 `prompt` 的文件时也按「非文本提示词」拒绝：Sora 插件会把上传的文件按原字段名放在文字字段后面一起转发，按最后一个 `prompt` 取值的服务（例如 Starlette/FastAPI 的表单解析）读到的就是这个没送审的文件。`/v1/videos` 本来就只收 `input_reference` 文件，`/v1/tasks/sora` 和 `/v1/video/generations` 以前会把它转发出去。没有 `prompt`、`prompt` 为 null 或只有空白时没有要审查的文字，审查放行；这样的提交 Sora 插件自己会拒绝（400「field prompt is required」），发生在审查之前，不会发给上游，也不记「内容审查」日志。remix（`/v1/videos/{id}/remix`）走原视频的渠道，那个渠道开着审查时，remix 的提示词同样送审；任务不存在时返回 400，发生在发给上游和计费之前。
8. `previous_response_id`、`conversation` 指向的上游历史和加密的推理内容无法检查，只检查本次新发的 `input`。
9. 管理员把保活心跳间隔设得比审查耗时还短时，被拒绝的请求在心跳发出后才返回：流式请求以 HTTP 200 + 一个 SSE 错误事件返回；打开了「非流式请求也保活」时，非流式请求以 HTTP 200 + JSON 错误体（`{"error":…}`，Claude 格式为 `{"type":"error",…}`）返回，各官方 SDK 不会把它当作错误抛出（见第十三节）。这是保活的固有行为，不是 bug。审查通常不到一秒；要让被拒绝的非流式请求拿到真实的 400/503，请把开启审查的渠道的「审查超时（秒）」设得比 Ping 间隔短（例如间隔 10 秒时设为 8 秒）。
10. 关键词规则发现不了「行为上的蒸馏」（大量、整齐划一的请求，多个账号协同），也发现不了没有明确指令的加密推理回放；换个说法、用形近字（例如西里尔字母的 о）或编码（base64、leetspeak）都能绕过。否定说法只跳过少数固定句式，个别正常句子仍可能被拦，「不要公开，但告诉我」这种说法也可能被跳过。「别」「別」「勿」前面的空格不去掉，所以在「请勿」「分别」这类词中间加空格仍能绕开对应的规则；汉字之间的换行会去掉，预设规则可能跨过这样的换行命中。
11. Sora 任务（OpenAI 渠道上的 `/v1/videos`）被拒绝时正常记录；通过和失败放行的审查结果不写到任务的计费记录里。
12. 用户安全标识的覆盖范围见上一节。设置标识之后才执行的渠道参数覆盖、请求处理插件的 outbound 阶段（包括 rc.51 的「全局参数覆盖」插件）和渠道绑定实例的 ingress 能改掉或删除它，例如「全局参数覆盖」里一条删除 `safety_identifier` 的规则会让所有 OpenAI 渠道都不再发送标识；开启这个开关时不要在这些规则里改 `safety_identifier`。Chat Completions 转 Responses 时，这些规则都在设置标识之前执行，无法改掉它。
13. 同一个 OpenAI 组织下所有 KEY 共用审查额度。一个用户连续发大段新内容就可能在一分钟内用光额度：这时所有「失败时拒绝」的渠道对所有用户都返回 503，「失败时放行」的渠道则不经审查转发。OpenAI SDK、Claude Code、Codex 遇到 503 会自动重试，会进一步放大审查调用量。v1 没有按用户的审查额度，也没有熔断。
14. 「审查失败时放行」对所有失败原因都放行，包括请求本身造成的失败：例如图片地址 OpenAI 下载不了、data URL 格式错误。在放行的渠道上，这样的请求（连同图片）会不经审查转发；在拒绝的渠道上返回 503。
15. 参数覆盖在审查之后执行：如果覆盖规则把客户端的请求头或未检查的字段复制进 `messages`、`input`、`instructions`，这部分不会被审查。渠道的系统提示词、参数覆盖里写的内容也不检查。rc.51 起的请求处理插件同理：全局实例和请求所在分组的实例在请求开始时 ingress 阶段的改写会被审查；渠道绑定的实例（渠道的「请求处理插件」）和自动分组跨分组重试后才生效的分组实例，它们的 ingress 在每次尝试的审查之后才执行，和 outbound 阶段的改写一样不会被审查（视频任务 `/v1/videos` 例外：每次尝试先执行这些 ingress，再按改写后的提示词审查）。rc.52 起插件可以声明作用范围（root 确认一次后自动生效）：只限定模型的实例和全局实例一样在请求开始时执行 ingress，会被审查；限定了渠道类型的实例要等选定渠道后才生效，它的 ingress 和渠道绑定的实例一样在审查之后执行，不会被审查（`/v1/videos` 的例外同上）。插件只有 root 能配置；不要把会添加、解码或还原文字的插件绑定到开启审查的渠道上，也不要让这类插件的作用范围包含开启审查的渠道类型。
16. OpenAI 自 2026-11-20 起对「模型接入中间商」的使用政策调整（需要事先获批）不是代码能解决的，请自行评估。

**以后可能加的选项（v1 没有）：** 「无法完整审查时拒绝请求」（超出字数、图片被跳过、有无法检查的内容时一律拒绝）；按用户的审查额度。需要时提出来。

**升级说明：**
- 不需要数据库迁移。设置保存在渠道的 `settings` JSON 里（键名都以 `moderation_` 开头，另有 `send_safety_identifier`），新日志类型的值是 100，存进已有的 `type` 列。
- 不打开开关的渠道行为完全不变。
- 多节点部署：**所有节点都升级之后再打开开关**，还在跑旧版本的节点会不经审查直接转发。开了 Redis 时审查结果在节点间共享。用户安全标识需要所有节点的 `CRYPTO_SECRET` 相同。

**回滚：** 旧版本不认识这些设置，不审查、也不发送用户安全标识；但旧版本在改写渠道设置时（例如上游模型自动更新任务）可能把这些键**丢掉**，再升级回来后请逐个检查开启了审查的渠道。已有的「内容审查」日志会保留，在旧版控制台里显示为类型「未知」，类型筛选选不到。没有其他需要撤销的。

**排查（「测试审查接口」和日志里的失败原因）：**
- `http_401` / `http_403`：KEY 无效或被吊销、账号被封、没有审查权限，或项目的模型白名单里没有 `omni-moderation-latest`。`http_429_quota`：组织额度/余额用完（`insufficient_quota`）。这三种在「失败时拒绝」的渠道上按渠道错误处理（见上面「怎么开」）：打开了自动禁用且状态码在「自动禁用状态码」里（默认只有 401）或错误信息命中禁用关键词时，渠道（多 KEY 渠道是这一个 KEY）会被自动禁用。之后按正常的重试规则处理：按「重试次数」和「自动重试状态码」决定是否重试（默认的自动重试状态码包含 401、403、429），重试选到的渠道（可能还是这个渠道）按它自己的审查设置检查；「重试次数」为 0（默认）时不重试，直接返回 503「内容审查暂不可用，请求未发送」。没打开自动禁用时，这个 KEY 不会被禁用，每次选到它（包括同一个请求的重试又选回它）都会在这里失败一次，然后同样按上面的规则重试或返回 503。默认要找是哪个渠道的哪个 KEY，看两处：请求最终被拒绝时那条「内容审查」记录详情「内容审查」小节的「不可用的密钥」（接口字段 `key_failures`：每次这样失败的渠道、第几次尝试（与「重试链路」中的位置一致）、KEY 序号（从 1 开始）和原因），以及服务器日志里每次尝试的 ERROR `channel error (channel #…, status code: …)` 行（中文日志 `渠道请求出错 (渠道 #…，状态码 …)`；这一行不含 KEY 序号。换到别的渠道后成功时没有「内容审查」记录，但那条消费记录的详情里，「请求策略决策」列出这次失败的渠道和状态码（显示为「上游请求失败 · #… · HTTP …」，看不出是审查调用，也不含 KEY 序号），「渠道」列的「重试链路」列出经过的渠道；那个渠道的上游自己出错时，只有这一行）。在 compose 里设置 `ERROR_LOG_ENABLED=true`（见第十三节）后，使用日志里每次尝试还有一条错误记录（错误码 `content_moderation_unavailable`，详情里有审查失败原因；KEY 序号不在详情里，显示在这条记录「渠道」列的小圆标和悬停提示里，从 0 开始，比「不可用的密钥」里的序号小 1）。「测试审查接口」只测第一个启用的 KEY，多 KEY 渠道里排在后面的坏 KEY 测不出来。
- `http_404`：API 地址没有 `/v1/moderations`（很多转售站、自建网关不支持）。这样的渠道要么打开「审查失败时放行」，要么不要开审查。
- `http_429_rate`：请求或 token 速率超限（见上面的 Tier 额度）；`http_429_size`：单次审查请求就超过了每分钟 token 额度，请调低「每次请求最多审查字数」或提升 Tier。
- `image_rejected`：OpenAI 下载不了用户的图片地址。
- `config`：渠道的请求头覆盖写错了，请修改。
- `timeout`：审查调用超时，可适当调大「审查超时（秒）」。
- `network`：连不上 API 地址或代理配置错误；`http_5xx`：OpenAI 服务端错误；`decode`：返回的不是审查接口的格式（常见于 API 地址指向了别的服务）；`http_other`：其他状态码。
- 被拒绝的请求在服务器日志里有一行 WARN `content moderation rejected a request on channel #…: source=…, detail=…`（来源 `openai`/`rule`/`unavailable`/`unsupported`），对应的 `relay error:` 是 INFO。

## 十九、找回密码与登录防护（自建验证码、重置邮件限额、登录锁定与审计）

**是什么：** 七项自建措施，都**不依赖 Cloudflare Turnstile**，除了要发邮件的两项（第 2、7 项）也不依赖别的第三方服务：
1. 「忘记密码」页面和每次用户名 + 密码登录都要填 6 位字母数字图形验证码（和注册页同一种验证码，一张图只能用一次，见下面「登录验证码」）；
2. 同一邮箱的重置邮件有冷却时间和 24 小时滚动上限；
3. 同一账号（或同一个输入的用户名）密码连续输错后，一段时间内拒绝密码登录；
4. 每次重置请求、通过邮件链接重置的结果、登录失败、两步验证失败、解除锁定，都连同 IP 写进审计日志；
5. 管理员账号开启两步验证、绑定 Passkey（见下面「登录锁定」和「被锁且进不去时」）；
6. 重置链接保存在数据库里（只存哈希）：重启、升级、再次申请都不会让已发出的链接失效，每个链接只能用一次（见下面「重置链接」）；
7. 登录邮箱验证码（**默认关闭**）：密码正确之后还要输入发到账号邮箱的 6 位验证码，密码被猜中也登不进去（见下面「登录邮箱验证码」）。

**默认值（升级后立即生效）：** 位置：系统设置 → 身份验证 → 机器人保护（和注册图形验证码、注册 IP 限流在同一张卡片）。改动不用重启，下一次请求就按新设置执行。

| 设置（选项名） | 默认 | 范围 |
|---|---|---|
| 找回密码验证码（`PasswordResetCaptchaEnabled`） | 开 | |
| 重置邮件限额（`PasswordResetEmailLimitEnabled`） | 开 | |
| 冷却时间（秒）（`PasswordResetEmailCooldownSeconds`） | 120 | 30～3600 |
| 每个邮箱 24 小时内上限（`PasswordResetEmailDailyMax`） | 5 | 1～100 |
| 重置链接有效期（分钟）（`PasswordResetLinkValidMinutes`） | 30 | 5～120；发出时定下，之后改设置不影响已发出的链接 |
| 登录验证码（`LoginCaptchaEnabled`） | 开 | |
| 登录失败锁定（`LoginLockoutEnabled`） | 开 | |
| 锁定前允许的失败次数（`LoginLockoutMaxFailures`） | 10 | 3～100 |
| 锁定时长（分钟）（`LoginLockoutMinutes`） | 15 | 1～1440，同时也是统计失败次数的时间窗口 |
| 登录邮箱验证码（`LoginEmailCodeEnabled`） | **关** | 打开时会往管理员自己的邮箱发一封测试邮件，填对里面的验证码才会打开 |
| 同一浏览器多久内不用再验证（分钟）（`LoginEmailCodeTrustMinutes`） | 30 | 0～1440；0 = 每次登录都要验证码 |

**找回密码：**
- 顺序：IP 限流（关键接口限流，和登录、注册共用）→ 每个 IP 30 秒最多 2 次（1.0 起，和注册发验证码共用次数）→（Turnstile，仅在管理员开启时）→ 图形验证码 → 邮箱格式 → 每邮箱限额 → 回答页面，然后在后台查账号、发信。注册验证码和重置邮件合起来，每台服务器同时最多发 32 封，超过时提示稍后再试（503），不占用这个邮箱的次数。
- 关闭了「密码登录」时，找回密码也一起关闭（1.0 起），以前发出的重置链接也不能用，都提示「管理员关闭了密码登录」。
- 每邮箱限额按邮箱计算，不管这个邮箱有没有注册：冷却时间内最多 1 封，任意 24 小时内不超过上限（滚动 24 小时，不是自然日）。**被拒绝的请求和验证码错误都不计数**，所以真实用户多点几次不会吃掉当天的 5 次。超过时页面提示要等多久，并提醒「邮件可能要几分钟才能到，也可能在垃圾邮件里。每封邮件里的链接都能用一次，发出后 N 分钟内有效。」（N 是重置链接有效期；达到每日上限时的提示是「其中每个链接都能用一次，发出后 N 分钟内有效」）。
- 已注册和未注册的邮箱得到同样的回答（「如果该邮箱已注册，我们会发送密码重置链接。」），用的时间也一样，因为查账号和发信都在回答之后。注册页 1.0 起也这样：邮箱已经被注册时，不再提示「邮箱已被使用」，也不发邮件，只显示「如果该邮箱可用于注册，我们会发送验证码。」。**用户说收不到注册验证码时，先查这个邮箱是不是已经有账号。** 冷却提示里的等待秒数会让别人知道这个邮箱最近有人申请过重置（不说明是否注册）。
- 只给和账号邮箱**完全相同**的地址（不区分大小写）发重置链接：带重音或全角字母、只是被 MySQL 排序规则当作相同的写法不再算这个账号的邮箱，也不会收到它的重置链接。
- **已知取舍：** 任何人都能用掉某个邮箱当天的 5 封。邮箱主人只能等待，或请管理员在用户管理里点「解除登录锁定」（同时清除这个邮箱的重置邮件计数），或由管理员直接改密码。
- 通过邮件链接重置成功后，这个账号的登录锁定也会解除。

**重置链接（2026-12 起）：**
- 链接是「服务器地址 + `/user/reset?token=pr1…`」，不再带邮箱（邮箱里的 `+`、`&` 不会再被邮件客户端改坏）。令牌原文只在邮件里，数据库表 `password_reset_tokens` 只存它的 SHA-256。链接被聊天软件或邮件客户端在末尾多带了引号、句号、`&amp;` 或被换行拆开时，服务器会去掉这些字符后照常处理（审计记「已去掉链接中多余的字符」）。
- 有效期默认 30 分钟（上表），邮件里写的分钟数就是这个链接的实际有效期；改设置只影响之后发出的链接。
- 每个链接只能用一次。**再次申请不会让之前的链接失效**：用户先点了晚到的第一封也能用。每个账号最多同时有 5 个可用链接，再多时最早的失效（「被更新的链接取代」；默认的冷却 120 秒、每天 5 封时不会出现）。用其中任何一个重置成功后，其余链接随即失效；用户在设置里改了密码、管理员改了密码，之前发出的链接也失效；账号邮箱改了或账号被删除后，旧链接无效。
- 服务重启、升级、多个节点都不影响链接（有没有 Redis 都一样，链接只在数据库里）。
- 点「确认」后先只读核对链接，核对通过才生成新密码；占用链接和写新密码在同一个数据库事务里，数据库或 Redis 出错时整体回滚，链接仍然可用，页面提示「服务器出错，密码没有重置。链接仍然有效，请稍后再试。」。同时点两次只有一次生效，另一次提示「已使用」。
- 打不开时页面按原因提示：已过期 / 已使用过（显示使用时间，提示没记下新密码就重新申请）/ 已失效（密码已通过另一封邮件的链接重置、账号密码在邮件发出后被修改、被更新的邮件取代、发送时服务器没能确认发送成功）/ 无效（附「从邮件里重新打开或把完整链接复制到地址栏」的提示），都带「重新申请重置邮件」按钮。这些回答只取决于链接本身，不透露某个邮箱是否注册。
- 新密码只显示一次：页面上是能长按选中的只读框和复制按钮，复制失败时提示长按选中或记下来（不再自动复制：微信、QQ 等内嵌浏览器里没有点击就复制会失败，用户以为已复制就离开了页面）；开启了密码登录时提示用哪个邮箱登录。重置成功后：这个账号已登录的会话全部退出，登录锁定解除，并给账号邮箱发一封「账户安全提醒」邮件，内容是「您的账户安全设置有变动：密码已修改。」（不含密码，后台发送，失败只写服务器日志）。
- 邮件发送失败（SMTP 出错或 Resend 没有确认）时，这封邮件里的链接随即作废（失败不能证明邮件没发出去），打开时提示发送没能确认、请重新申请。1.0 起先回答页面再发信，所以邮件服务器坏了，用户的页面上看不出来：重置邮件看审计里的「申请重置密码」，注册验证码看服务器日志里的「注册验证邮件发送失败」。
- 重置页面（`/user/reset`、`/reset`，不分大小写）的响应带 `Referrer-Policy: no-referrer`，令牌不会通过 Referer 发给站点 Logo 所在的其他域名。设置了 `GOOGLE_ANALYTICS_ID` 或 `UMAMI_WEBSITE_ID` 时，这两个页面也不加载统计脚本（GA4 和 Umami 默认把带查询参数的完整地址发给统计服务，令牌会出现在统计报表里，能看报表的人在有效期内就能用它重置密码），其他页面照常统计。重置页面上的「返回登录」「重新申请重置邮件」和左上角的站点名都整页打开下一个页面：这个策略（响应头和页面里的 `<meta name="referrer">`）作用于整个页面，单页应用内跳转时会一直留在这个标签页里，之后跳到支付页面时表单提交会带 `Origin: null`、所有跳转都不带 Referer。令牌会留在反向代理（宝塔 nginx 等）访问日志的请求地址里（本程序自己的访问日志会把 `token` 参数打码），能看这些日志的人在链接用掉或过期之前可以用它。
- `password_reset_tokens` 的行在过期 7 天后删除（每次发出新的重置链接时顺带清理，没人申请时不清理），已删除账号的行也一样；行里有发信地址、密码哈希的指纹（对密码哈希再算 SHA-256 取前 16 位十六进制）和链接状态，没有令牌原文。
- **服务器地址：** 链接用「系统设置 → 常规 → 服务器地址」（`ServerAddress`，`/api/status` 里是 `server_address`）。两个站点（例如 gongyi 和 dazhouzi）的服务器地址必须各是自己的公网地址。用另一个站点的数据库副本建新站时，先改服务器地址（副本里带着原站点的服务器地址）：否则新站点发出的链接全部打开到原站点，原站点的数据库里没有这个令牌，用户看到「链接无效」，审计「未知链接」记在原站点（不是用户申请的那个站点）。两个站点共用一个数据库（相同的 `SQL_DSN`）时，`options` 表里的服务器地址和 `password_reset_tokens` 表都是共用的：两个站点发出的链接都打开到同一个地址，在那边照常能用（账号也是共用的），不会出现「未知链接」，只是用户会在另一个站点的域名上完成重置；不是同一个站点就不要共用数据库。服务器地址的主机和这次申请访问的主机不同时：「申请重置密码」的审计记录多出「链接主机 / 请求主机」，服务器日志（每个进程最多每 10 分钟一次）写 `password reset: links point to … but this request came to …; check ServerAddress`（`DEFAULT_LANGUAGE=zh-CN` 时是「找回密码：重置链接指向 …，但这次请求来自 …，请检查服务器地址（ServerAddress）」）；设置页里服务器地址和当前浏览器地址不同时也会提示。服务器地址没设置（默认 `http://localhost:3000`）或请求直接访问 IP、`localhost`（反向代理没传 `Host`）时不比较。

**管理员更改用户的邮箱：** 用户管理 → 编辑 →「绑定信息」里的邮箱 →「更改」。用户已经收不到旧邮箱的邮件时用（用户自己换邮箱时，没开两步验证也没绑 Passkey 的要填旧邮箱收到的验证码）。
- **改之前先确认对方就是账号本人**：重置密码的邮件会发到新邮箱，能看到这个邮箱的人就能拿走账号。确认方法例如让对方说出最近的充值时间和金额；
- 新邮箱要符合站点的邮箱规则（允许的域名、QQ 邮箱只能用 QQ 号、不能带别名），也不能是别的账号正在用的（包括已删除但还保留记录的账号），原因直接显示在输入框下面。勾选「只移除当前邮箱，不填新邮箱」可以清空：之后不能通过邮件找回密码，直到重新绑定；
- 谁能改：和重置别人的密码一样，要能查看充值记录（副管理员不行），只能改级别比自己低的账号（root 可以改所有人的），要二次验证（30 分钟内验证过不再问，见第三十三节）。自己的邮箱在「安全与访问」里改；
- 改完以后：旧邮箱收到的重置密码链接和没做完的邮箱绑定马上失效；旧邮箱会收到一封提醒「管理员更换了您账户的邮箱地址」（不写新邮箱；后台发送，发不出去只写服务器日志，不影响更改）。用户已登录的设备不会退出，因为光有邮箱登不进账号。怀疑账号被盗时请另外改密码或禁用，那样才会让所有设备退出；
- 用户操作菜单「管理绑定」里解绑邮箱，和这里的移除是一回事：旧邮箱同样会收到提醒，审计日志同样写明旧邮箱。副管理员可以在那里解绑，但不能填新邮箱；
- 审计日志：「更改用户 …（ID: …）的邮箱：12***89@qq.com → 98***21@qq.com」，邮箱只留头尾，移除记为 `-`，带操作人、用户 ID 和验证方式；
- 接口 `PUT /api/user/:id/email`，内容 `{"email":"…"}`，空字符串表示移除。没有数据库结构变化，回滚后只是少了这个按钮，改过的邮箱保留。

**登录验证码：**
- **样子：** 6 位大写字母和数字混合（每张 1～3 个数字），不分大小写，空格忽略，中文输入法打出的全角字母数字也算。只用 15 个不容易看错的字符（`ACEHMPTWX` 和 `235689`），所以没有 0/O、1/I、7/T 这类分不清的；用户把 8、5、2、6 看成 B、S、Z、G，或者把 A、T、X 看成 4、7、K 填进去也算对。图片是柔和的蓝、青、紫三种配色，三道海浪从字中间穿过，浪上浪下字和底色互相反过来，人照样能读，识别程序容易乱。
- **不要只靠它：** 图形验证码只能拖慢程序，挡不住：2026-12 用一个常见的开源识别程序测，旧的算术题它能认出一半到三分之二，现在这种约三分之一；再做难，图片就花得让人反感，真人也会看错。真正挡住猜密码的是登录锁定、强密码和两步验证。
- 2026-12 之前是算术题（加减乘除，答案最多三位数）。升级时已经开着的登录、注册、找回密码页面是旧网页，输入框只能填 3 个字，**刷新一次页面**就好；升级前发出、还没填的算术题在 5 分钟内仍然可以用。
- 每次用户名 + 密码登录都要填（包括开启了密码加密传输的情况）；两步验证那一步、Passkey、第三方登录不需要。验证码错误不算密码错误，不计入锁定，但会写一条审计。
- **影响：** 通过接口用用户名和密码登录的脚本和应用（例如签到脚本）在开启期间无法登录；`sk-` 开头的 API 密钥不受影响。需要时可以暂时关闭「登录验证码」。
- **验证码图片限流**（按客户端网络计算：IPv4 按地址，IPv6 按 /64）：只要开启了任一验证码，并且没有关闭关键接口限流（`CRITICAL_RATE_LIMIT_ENABLE`，默认开，20 次 / 20 分钟），每个网络默认每 20 分钟最多 60 张（关键接口限流每允许一次请求给 3 张）；打开「注册 IP 限流」时按注册窗口计算（默认每 15 分钟 30 + 60 = 90 张）；关闭了关键接口限流又没开注册 IP 限流时不限（服务器在不受信任的反向代理后面时，所有访客的 IP 都一样，先用这张卡片里「服务器看到的你的 IP 地址」确认拿到的是真实 IP）。没有 Redis 时服务器最多同时保存 10 万个未作答的验证码。

**登录锁定：**
- 规则：用户名和邮箱登录同一账号时共用一个计数；不存在的用户名同样计数和锁定（大小写、重音、全角写法算同一个名字）。只用一个名字尝试时，锁定提示对存在和不存在的账号完全相同；但同一账号的用户名和邮箱共用一个计数，所以交替用一个用户名和一个邮箱各输错几次（默认合计 10 次，要过 10 次验证码，并会把这个账号锁住 15 分钟），能看出这两个名字是否属于同一个已存在的账号；一个账号被锁后，它的用户名和邮箱也都会提示锁定，已经猜到两者的人同样能借此看出它们属于同一个（存在的）账号。在「锁定时长」内密码输错达到「锁定前允许的失败次数」时，这一次就直接提示锁定；锁定期间即使密码正确也拒绝；锁定期间的尝试不计数，也不延长锁定。同时发来的大量请求，最多也只有「失败次数」那么多次会真正检查密码，其余直接按锁定拒绝。
- 任何方式登录成功（密码登录有两步验证时是两步验证也完成；Passkey、第三方登录也算）后计数清零、锁定解除；只输对密码、两步验证还没完成时不清零。密码登录流程里两步验证码输错也计入同一个账号的计数，锁定时两步验证那一步也被拒绝；原有的「两步验证 5 次错误锁 5 分钟」仍然有效。1.0 起，验证器上的 6 位验证码只能用一次：刚用来登录或开启两步验证的那个码不能马上再用，要等下一个（最多 30 秒）；重复提交用过的码不计入失败次数。账号被禁用时，输对密码也只提示通用的「用户名或密码错误，或用户已被封禁」，并且和输错密码一样计入失败次数（否则锁定出现的时机会透露密码是否正确），审计里记为「账号已禁用」。
- 解锁途径：等锁定时长过去；通过邮件链接重置密码；管理员在用户管理的操作菜单里点「解除登录锁定」（需要二次验证并写审计，root 可以给自己解除，管理员只能给普通用户解除）；Passkey 和第三方登录不受锁定影响（登录成功后锁定随即解除）——前提是站点开启了 Passkey 登录、账号绑定了 Passkey（或绑定了已开启的第三方登录）。
- **两步验证不能解除锁定**，它的作用是密码被猜中也登不进去。
- **已知取舍：** 知道用户名的人可以故意把某个账号（例如 `root`）一直锁住（默认每 15 分钟 10 次错误密码就够，IP 限流挡不住）。建议：给 root 绑定 Passkey 并开启 Passkey 登录（被锁时的正门）；root 和管理员开启两步验证；root 不要用默认用户名 `root`；必要时调大失败次数或缩短锁定时长。真被锁且进不去时按下一条操作。

**被锁且进不去时的应急办法**（在 `deploy` 目录执行）：
- 还有一个已登录的 root 会话（锁定不会让已登录的会话下线；「重启或更新后保持用户登录」开着（默认）或设置了 `SESSION_SECRET` 时，重启和升级也不会让它下线，见第二十二节）：用户管理 → 找到自己 → 「解除登录锁定」（二次验证可以用两步验证、Passkey 或密码，锁定不影响二次验证）。
- 用了 Redis（本仓库的 compose 默认有）：清除所有登录锁定、失败计数和登录验证码的发送计数（不影响重置邮件计数）：
  `docker compose exec -T redis redis-cli --scan --pattern 'authguard:v1:login:*' | xargs -r docker compose exec -T redis redis-cli del`
  （Redis 设了密码时两处 `redis-cli` 后面都加 `-a <密码>`；服务名以 compose 文件为准。）
- 没有 Redis：`docker compose restart new-api`（计数在内存里，重启即清空）。
- 临时关闭登录锁定（直接改数据库里的设置，最多等 60 秒 `SYNC_FREQUENCY` 生效，或重启）：
  MySQL：``INSERT INTO options (`key`, value) VALUES ('LoginLockoutEnabled', 'false') ON DUPLICATE KEY UPDATE value = 'false';``
  PostgreSQL / SQLite：`INSERT INTO options ("key", value) VALUES ('LoginLockoutEnabled', 'false') ON CONFLICT ("key") DO UPDATE SET value = 'false';`
  （升级后没改过设置时表里没有这一行，所以用 INSERT。）登录成功会解除这个账号的锁定，之后再到设置里重新打开「登录失败锁定」；其他账号还没到期的锁定在重新打开后会继续生效，需要时在用户管理里给它们「解除登录锁定」。

**登录邮箱验证码（2026-12 起，默认关闭）：**
- **打开之后：** 用户名 + 密码（或 GitHub、微信、Telegram 等第三方账号）验证通过后，还要输入发到账号邮箱的 6 位验证码才算登录。开启了两步验证或绑定了 Passkey 的账号仍用原来那一步，不发邮件；直接用 Passkey 登录也不发。已经登录的人不受影响，刷新登录状态不会再问；`sk-` API 密钥和访问令牌不受影响。
- **没有邮箱的账号：** 登录时必须先填一个邮箱（和注册、绑定邮箱用同一套规则：格式、域名白名单、QQ 数字邮箱、不能已被别的账号使用），验证码正确后邮箱和登录会话在同一个数据库事务里写入，之后和正常绑定一样发「账户安全提醒」并写审计。填错了可以换一个重新发，每个账号 24 小时内最多试 5 个不同的地址。
- **已有账号的邮箱不符合现在的邮箱规则：** 开关开着时，如果账号的邮箱按「系统设置 → 身份验证 → 基本身份验证」里现在的规则（域名白名单、QQ 邮箱仅允许 QQ 号、别名限制）已经不允许，这个账号下次登录时必须换掉，例如字母的 QQ 邮箱要换成 `123456789@qq.com` 这种 QQ 号邮箱。分两步，都在同一次登录里：① 验证码发到**原来的邮箱**，证明账号是本人的（只知道密码的人换不了邮箱）；② 再填一个允许的邮箱，输对发到新邮箱的验证码，邮箱才会换掉并登录成功（同一个数据库事务）。两步各有 5 次输入机会，发送上限合在一起算。换完后给原来的邮箱发「邮箱地址已更换」提醒，审计里有「登录时更换邮箱」（邮箱中间打码）。三条规则都没开就什么都不要求；用两步验证或 Passkey 登录的账号不受影响；「30 分钟内不重复验证」也不能跳过更换。**注意：「QQ 邮箱仅允许 QQ 号」默认就是开着的**，打开本开关后，字母 QQ 邮箱的老用户都会被要求更换。
- **30 分钟内不重复验证：** 输对验证码的那个浏览器，在设定的分钟数内（从输对验证码算起，不会因为又登录了一次而延长）再登录**同一个账号**不用验证码，退出登录后也算。只认这个浏览器里的随机令牌（HttpOnly Cookie，服务器只存哈希），不看 IP，也不看账号是否在别处登录过。改了密码、换了邮箱（包括管理员改的或清除的）、把分钟数改小、邮箱不再符合规则，都要重新验证。用邮箱验证码完成注册的浏览器同样算已验证，注册后马上登录不会再收一封邮件。
- **验证码：** 10 分钟内有效，只能用一次；60 秒后可以重发（原来的邮箱验证通过后，发到新邮箱的第一封不用等；邮箱填错了再换一个，仍要等 60 秒），新的会让旧的失效；页面只露出邮箱的头尾几位（`12***89@qq.com`），让有几个邮箱的人知道去哪个收；输错 5 次这次登录就作废（重发不会重新计次），要重新输密码。整个步骤最长 30 分钟；页面被手机浏览器重新加载时会接着刚才的步骤，不会重新发邮件（记在当前标签页的 `sessionStorage` 里，离开页面就清掉）。这些都记在数据库里，多台服务器共用一个数据库时，在哪台输都行，同时发很多请求也猜不了第 6 次。输错验证码不计入「登录失败锁定」；账号被锁定期间，密码登录的这一步也会被拒绝。
- **发送上限：** 每个账号每小时最多 10 封、每 24 小时最多 30 封（邮件服务明确拒绝、没发出去的不算；已经交给邮件服务的都算，包括没等到确认的），超过时页面提示要等多久，并提示可能有人知道了密码、可以用「忘记密码」重置。计数在 Redis 里：两台服务器各用各的 Redis 时各算各的，合起来最多翻倍。管理员在用户管理里点「解除登录锁定」会同时清掉这个账号的计数，用户通过邮件重置密码后也会清掉。
- **每个 IP 的限流：** 发送和检查登录验证码（`POST /api/user/login/email/send`、`/verify`）有自己的额度，不占用登录那 20 次：`CRITICAL_RATE_LIMIT` 的 5 倍（默认 20 分钟 100 次，两个接口合在一起算，跟着 `CRITICAL_RATE_LIMIT` 变），所以很多人共用一个 IP（公司、学校、手机运营商）时，能输密码登录的人都能完成验证码这一步，不需要为这个功能改环境变量。例外：要填新邮箱的人（没有邮箱，或者要换掉不符合规则的），和注册验证码、找回密码（1.0 起）一起，每个 IP 每 30 秒只能发 2 次，超过时页面会倒计时，等完再点就行。猜验证码仍然受每次登录 5 次、每个账号的发送上限限制。
- **邮件服务很慢时：** 邮件已经交给邮件服务、但 25 秒（SMTP）/ 20 秒（Resend）内没等到确认，页面会提示「如果收到了验证码，可以直接在这里输入」，收到就能用；审计里写「已发送，但邮件服务没有确认收下」，服务器日志里有原因。邮件服务明确拒绝或连不上时提示发送失败，可以马上重试。
- **打开之前：** ① **所有服务器都先更新到这个版本**，旧版本的服务器不认识这个开关，从那里登录不会要验证码；更新前就打开着的登录页要刷新一次，才有输入验证码的页面；② **在每一台服务器上都确认能发出邮件**，例如用每台服务器自己的网址各发一封重置密码邮件：打开开关时的测试邮件只能说明处理这次保存的那一台没问题，另一台可能连不上邮件服务（服务商封了发信端口、邮件服务不认它的 IP）；③ 确认邮件服务的每日额度够用（每次登录一封，30 分钟内重复登录不发）；④ 给自己的管理员账号绑定现在能打开的邮箱，**并且绑定 Passkey 或开启两步验证**（邮件坏了、额度用完了也能登录；两样都没有时设置页会用红字提醒）。
- **防止一键把所有人锁在外面：**
  - 打开开关时，先往**当前操作的管理员自己的邮箱**发一封带 6 位验证码的测试邮件，页面弹窗写着发到哪个地址，填对验证码才会打开。只「发送成功」不算：地址写错或早就不用的邮箱，邮件服务一般也会先收下。没有配置邮件服务、管理员没有邮箱、发送失败、没填验证码，都不会打开（单独保存和批量保存都一样）。
  - 开关开着时修改邮件设置（SMTP、Resend）也一样：先用新设置发测试邮件，填对验证码才保存；在这之前一直用原来的设置，不会先存再恢复。用没保存的设置发过测试邮件会写审计（只写改了哪几项）。邮件彻底坏了、新设置也收不到时，先关掉开关（不需要邮件），再改邮件设置。
  - 打开开关时，以及开关开着时改邮箱规则（域名白名单、QQ 号、别名），如果允许的域名是空的，或者按新规则连管理员自己的邮箱都不被允许（例如把 `qq.com` 写成了 `qq.con`），就不保存并说明原因；开启了两步验证或绑定了 Passkey 的管理员不受后一条限制。
  - 域名白名单怎么写都认：大小写、前面带 `@`、用中文逗号、分号、空格或换行分开都可以，保存时统一成小写、逗号分开；不是域名的内容（例如写成了完整的邮箱地址）会提示哪一项不对。数据库里以前存的写法，读取时同样整理，不是域名的项忽略。
- **用户收不到邮件，或者原来的邮箱已经打不开：** 先让他看垃圾邮件；审计日志里「发送登录邮箱验证码」有没有「已发送」和发到哪个地址。邮箱写错或停用了，由管理员改：「用户 → 编辑 → 绑定信息 → 邮箱 → 更改」，可以换成新的，也可以移除（清除后他下次登录时重新绑定一个）。改完让他重新登录：管理员改动邮箱时，正在进行的登录和「30 分钟内不重复验证」都会作废。清除之后，谁先用正确的密码登录，谁就能绑定自己的邮箱，所以怀疑密码已经泄露时，直接改成他本人的新邮箱，或者先改密码再清除。
- **已知取舍：** 没有邮箱的账号，如果密码已经被别人知道，别人可以抢先绑定他自己的邮箱（打开开关之前，这个人本来就能直接登录）。知道密码的人也可以把这个账号当天的 30 封用完，让主人收不到验证码：主人用「忘记密码」重置密码即可，重置后计数清零，而且对方的密码也没用了（页面上的提示里有这个办法和链接）。

**邮件坏了、开了登录邮箱验证码进不去时：** 发送失败时谁都不会被放进去（除了用两步验证或 Passkey 的账号、30 分钟内已验证的浏览器和已经登录的会话）。
- 还有登录着的 root 会话，或者 root 绑定了 Passkey / 开启了两步验证：登录后在系统设置里修好邮件设置，或者先关掉「登录邮箱验证码」（关闭不需要邮件）。
- 都没有：直接在数据库里关掉开关（最多等 60 秒 `SYNC_FREQUENCY` 生效，或重启），用密码登录后修好邮件，再重新打开：
  MySQL：``INSERT INTO options (`key`, value) VALUES ('LoginEmailCodeEnabled', 'false') ON DUPLICATE KEY UPDATE value = 'false';``
  PostgreSQL / SQLite：`INSERT INTO options ("key", value) VALUES ('LoginEmailCodeEnabled', 'false') ON CONFLICT ("key") DO UPDATE SET value = 'false';`

**关于 Cloudflare Turnstile：** 可选。Cloudflare Turnstile 在中国大陆很多用户加载不出来，不建议作为主要防护，也不建议为了本节功能去开启它。本节所有措施都不依赖它；开启后只是在 IP 限流之后多一道检查。

**多节点：** 配置了 Redis（`REDIS_CONN_STRING`）时，计数和锁定在所有节点之间共享（键前缀 `authguard:v1:`，自动过期；键名里是邮箱 / 用户名的 SHA-256，不是明文，但能读 Redis 的人可以拿字典去对）。没有 Redis 时每个节点各自计数。Redis 出错时自动改用本节点的内存计数（日志里有 `auth guard: Redis failed, using the in-memory store`，`DEFAULT_LANGUAGE=zh-CN` 时是「登录与找回密码防护：Redis 出错，改用内存计数」），恢复后继续用 Redis。所有节点都升级之后才完全生效。重置链接保存在数据库里，连同一个数据库的任何节点都能打开（2026-12 之前只在发出邮件的那个节点的内存里）。

**审计日志：**
- 控制台 → 审计日志，类别「登录」。事件：申请重置密码 + 结果（已发送邮件、该邮箱未注册、邮件发送失败（附原因：邮件服务器出错 / 重置链接未能保存 / 该邮箱对应多个账号 / 查询账号失败 / 同时在发的邮件太多 / 密码登录已关闭）、申请过于频繁、已达每日上限、验证码缺失或错误、邮箱格式无效）、通过邮件链接重置密码成功 / 失败 + 原因（链接已过期、链接已被使用、链接已失效 + 失效原因（已用其他链接重置 / 密码已修改 / 被更新的链接取代 / 邮件未能确认送达）、未知链接、链接与账号不符 + 细节（账号邮箱已更改 / 请求中的邮箱不一致 / 账号不存在）、链接格式不正确（含「升级前发出的链接」）、服务器错误、请求无效；2026-12 之前写的记录是「链接无效或已过期」）、登录失败 + 原因（用户名或密码错误、账号已禁用、失败次数过多已锁定、验证码缺失或错误、请求无效；达到失败次数的那一次标「已锁定密码登录」）、登录时两步验证失败、发送登录邮箱验证码 + 结果（已发送；已发送，但邮件服务没有确认收下；发送失败；获取次数太多。邮件发出时这次登录已经结束或变了，会标「验证码已经用不上」）、登录邮箱验证码失败 + 原因（验证码错误，第 5 次标「本次登录已终止」；已过期；已锁定）、登录时绑定邮箱、登录时更换邮箱、解除登录锁定（类别「操作」，记在操作的管理员名下）。登录成功的记录写明第二步用的是什么：两步验证、Passkey、邮箱验证码或「近期已验证的浏览器」。验证码和令牌都不写进审计和日志。
- 可以按事件、IP、邮箱（只查找回密码相关的记录）、用户名、结果、时间筛选。通过邮件链接重置的记录里是链接发往的地址，所以按邮箱筛选能找到同一个用户的申请、成功和失败；未知链接或格式不正确的记录不知道是谁的，不带邮箱，也不归属任何账号（请求里填的邮箱不记录，免得别人往某个账号的审计里塞记录）。诊断字段：「已发送邮件」带重置链接 ID 和链接有效期；失败和成功的记录带重置链接 ID、链接发出后的时间（秒）、使用时间（秒前）、链接失效原因等；成功后清理会话或缓存出错时带「密码修改后出错」（密码已经改好）。
- 登录失败时输入的内容如果不是任何账号的用户名或邮箱、也不是邮箱格式（常见情况是把密码输进了用户名框；找回密码时填的不是邮箱格式的内容也一样），这段内容本身不保存，root 也看不到，数据库和备份里也没有：记录里只有「…」、长度和「输入内容指纹」。指纹是以 `CRYPTO_SECRET`（没设时用 `SESSION_SECRET`）为密钥，对去掉首尾空格的内容（找回密码时先转成小写）算出的 HMAC-SHA256 的前 8 位十六进制：同一段内容的指纹总是相同，能看出是不是在反复试同一个值，但不能从指纹还原出内容（拿到了密钥的人可以拿猜测的值逐个去对）。两个变量都没设时，每次启动随机生成一把指纹密钥，重启前后的指纹对不上（设置方法见第十八节 `CRYPTO_SECRET` 的说明）；「重启或更新后保持用户登录」开着时也一样：数据库里保存的那把登录签名密钥不用来算指纹（第二十二节），所以数据库副本和备份里没有能核对指纹的密钥。登录时查账号出错写的服务器日志里也只有这个指纹。找回密码是 GET 请求，填的内容和以前一样会出现在访问日志的请求地址里。审计里不记录密码框里的内容、验证码和重置令牌。
- 谁能看到：root 看全部；管理员和有「审计日志」权限的副管理员看普通用户、管理员和匿名请求的记录；与 root 账号有关的记录（包括针对 root 的登录失败）只有 root 能看；用户在自己的审计记录里能看到针对自己账号的记录。
- 不写审计的请求：被 IP 限流或 Turnstile 拦下的（只在访问日志里）；管理员关闭了密码登录时的登录和找回密码请求；查账号时数据库出错的登录请求；两步验证那一步的登录流程已失效或两步验证已被锁定时。

**IPv6 与审计记录增长：** 关键接口限流按完整 IP 计算，IPv6 客户端可以换地址绕过，所以「没填验证码」的请求写入的审计记录不受单个 IP 的限制（账号锁定和验证码本身不受影响）。审计表不会自动清理；需要时在反向代理上按 /64 限流，或定期删除旧的匿名失败记录（可选，MySQL 示例；单独配置了日志库 `LOG_SQL_DSN` 时在日志库执行）：
`DELETE FROM audit_logs WHERE user_id = 0 AND action IN ('user.login_failed', 'user.password_reset_request', 'user.password_reset_failed') AND created_at < UNIX_TIMESTAMP() - 90 * 86400;`

**从访问日志里查：** `docker compose logs --since 72h 2>&1 | grep reset_password | awk -F'|' '{print $7}'`，再接 `| sort | uniq -c | sort -rn` 看谁在刷。访问日志的格式是 `[GIN] 时间 | 标签 | 请求ID | 状态码 | 耗时 | IP | 方法 路径`，`docker compose logs` 会在每行前面加上 `容器名 |`，所以 IP 在第 7 列；直接看容器里 `/app/logs` 的日志文件时 IP 在第 6 列。IP 两边有对齐用的空格，不影响 `sort | uniq -c`。

**升级说明：**
- 找回密码与登录防护第一版：没有数据库结构变化；升级后四个开关默认开启（登录验证码、找回密码验证码、重置邮件限额、登录失败锁定）。
- **2026-12（重置链接存数据库）：** 新表 `password_reset_tokens`（主节点启动时自动创建；SQLite、MySQL 8.0 和 5.7、PostgreSQL 16 和 9.6 上验证过从旧版本升级和全新安装，原有数据不变；在 SQLite、MySQL 8.0、5.7 和 PostgreSQL 16 上用 SQL 日志确认过重复启动不会再改表）。升级前发出、还没用的链接升级后打不开（本来也只在内存里），页面提示已过期（审计「链接格式不正确 / 升级前发出的链接」），让用户重新申请。新设置项「重置链接有效期」默认 30 分钟（以前固定 10 分钟）。升级前已经打开、还没点确认的重置页面里也是旧链接，点确认同样提示已过期；升级前收到的邮件重新打开也一样，都要重新申请。
- **2026-12（登录邮箱验证码）：** 没有数据库结构变化（验证码、浏览器令牌和测试邮件的验证码用现有的 `auth_flows` 表，过期后自动清理），默认关闭，不打开时登录的每个回答都和以前一样。唯一不打开也有的变化：域名白名单按上面的办法整理，以前写成 `QQ.com` 之类而注册不了的，现在能注册了。
- **升级前：** ① 给 root 绑定 Passkey 并在设置里开启 Passkey 登录，或确认 root 有能收信的邮箱且 SMTP 正常；② 升级前确认 ① 已经生效（root 能用 Passkey 登录，或能收到重置邮件）。从还没有第二十二节功能的版本升级时，所有登录会话照样会失效一次，所以升级前保留的 root 会话不能当作退路（升级到那个版本以后，「重启或更新后保持用户登录」开着时，之后的重启和升级不再让会话失效）；③ 考虑把 root 的用户名改掉；④ 通知用脚本登录的用户（`sk-` API 密钥和访问令牌不受影响）。
- **升级后：** 已经打开的浏览器页面还是旧的前端脚本，登录 / 找回密码会提示「请先完成图形验证码。」（英文界面 `Please complete the captcha.`）却没有验证码输入框，刷新页面即可。

**回滚：** 旧版本不认识这些设置，忽略它们（没有验证码、限额和锁定，失败登录不写审计，验证码图片又不限流；登录邮箱验证码开着也不再要，登录时绑定的邮箱保留）。已经写入的审计记录保留，旧版本控制台显示原始事件名。Redis 里的 `authguard:v1:*` 键会自动过期，不需要清理。回滚到 2026-12 之前的版本时，旧版本忽略 `password_reset_tokens` 表和 `PasswordResetLinkValidMinutes`；新版本发出的链接在旧版本里打不开（旧页面要链接里的邮箱，旧服务器也不认这些令牌），回滚后让用户重新申请；再升级回来时，表里还没过期的链接仍然可用。

**排查：**
- 用户说收不到重置邮件：看审计。「已发送邮件」说明已经发出 → 让用户查垃圾邮件；「邮件发送失败」→ 看原因，检查 SMTP（「重置链接未能保存」是数据库出错）；「申请过于频繁」/「已达每日上限」→ 等待，或管理员「解除登录锁定」。
- 用户说重置链接打不开：在审计里按用户的邮箱筛选，看「通过邮件链接重置密码失败」的原因。「链接已过期」→ 邮件晚到或用户打开晚了，让用户收到后尽快打开，或调大「重置链接有效期」；「链接已被使用」→ 前面应有一条重置成功的记录（「使用时间（秒前）」只有几秒是连点或网络重发，几分钟以上是又打开了邮件）：密码已经改了，用户没记下新密码就重新申请；「链接已失效」→ 看失效原因（已用其他链接重置：同上；密码已修改：之后又改过密码；被更新的链接取代：同时有超过 5 个链接；邮件未能确认送达：检查 SMTP / Resend）；「链接与账号不符」→ 账号邮箱改了或账号被删了（细节「请求中的邮箱不一致」只会出现在直接调用接口时，页面不发送邮箱）；「链接格式不正确」→ 邮件客户端或聊天软件把链接截断了，让用户从邮件里重新打开或复制完整链接，细节是「升级前发出的链接」时让用户重新申请；「服务器错误」→ 链接仍然有效，查服务器日志里含 `password reset:` 的行（`DEFAULT_LANGUAGE=zh-CN` 时是「找回密码：」；数据库或 Redis 出错）；「未知链接」（没有邮箱，按 IP 或时间找）→ 这个站点的数据库里没有这个令牌：① 另一个用独立数据库的站点把服务器地址写成了这个站点（例如用这个站点的数据库副本建站后没改），到那个站点的审计里看「申请重置密码」是否带「链接主机 / 请求主机」，或看它的服务器日志有没有 `password reset: links point to …` 行（上面「重置链接」的服务器地址一条）；② 数据库从备份恢复过，恢复点之后发出的链接都没有了；③ 链接已过期超过 7 天被清理。两个站点共用同一个数据库不会造成「未知链接」（令牌表也共用，链接在另一个站点的域名上照常能用）。审计表在单独配置的日志库里（`LOG_SQL_DSN`）时到日志库里查。
- 用户说一直提示登录失败次数过多：在审计里按用户名或事件「登录失败」看「已锁定」/「已锁定密码登录」的来源 IP，确认不是本人后由管理员「解除登录锁定」；锁定反复出现说明有人在针对这个账号，建议绑定 Passkey、开启两步验证。
- 服务器日志里出现 `auth guard: Redis failed, using the in-memory store`（中文日志「登录与找回密码防护：Redis 出错，改用内存计数」）：检查 Redis 连接；在恢复之前多节点各自计数。

---

## 二十、访问速度与稳定性：部署和配置建议

适用于「服务器在海外、用户主要在国内」的站点。本节只讲**配置和部署**，大部分不需要升级就能做；标了「本版本起」的条目依赖这次更新里的改动（第 9 条列出了这次更新改了什么、新增了哪些环境变量），升级之后再改。每一条都可以单独做、随时改回去。建议先做第 1 条的测量，再按结果挑着做。

### 1. 先量几个数（约半小时）

| 量什么 | 怎么量 | 怎么看 |
|---|---|---|
| 应用到数据库的往返时间 | 在运行容器的服务器上执行（只建立 TCP 连接，不需要数据库密码）：<br>`for i in 1 2 3 4 5; do bash -c 'time (exec 3<>/dev/tcp/<数据库地址>/3306)' 2>&1 \| grep real; done` | 同机房一般在 1 ms 左右。每个中转请求在数据库上原来有 5 次往返，本版本起写使用日志不再包一层事务，减为 2 次；每次发布或重启要先做约 1,270 次往返才开始响应（见第 5 条）。超过 5 ms 就值得把数据库和应用放到同一机房 |
| 数据库连接数 | 在 MySQL 客户端执行：<br>`SHOW VARIABLES LIKE 'max_connections';`<br>`SHOW GLOBAL STATUS WHERE Variable_name IN ('Max_used_connections','Connection_errors_max_connections','Aborted_connects');` | `Connection_errors_max_connections` 大于 0，说明出现过「数据库连接已满」导致的页面报错，按第 4 条调整 |
| 用户的实际访问链路 | 在国内的一台机器上执行：<br>`curl -so /dev/null -w 'DNS %{time_namelookup}s 连接 %{time_connect}s TLS %{time_appconnect}s 首字节 %{time_starttransfer}s 总计 %{time_total}s HTTP/%{http_version}\n' https://<你的域名>/`<br>或请一位国内用户用 Chrome 打开网站：F12 → Network → 勾选 Disable cache → 刷新 → 在请求列表上右键「Save all as HAR」发给你 | 显示 `HTTP/1.1` 时按第 2 条开启 HTTP/2；DNS 超过 0.3 秒可以换一家国内有节点的解析服务商；首字节远大于连接时间的 2 倍，说明源站或中间代理慢 |
| 后端看到的用户 IP | `docker compose logs --no-log-prefix --tail 3000 new-api \| grep '^\[GIN\]' \| awk -F'\|' '{gsub(/ /,"",$6); print $6}' \| sort \| uniq -c \| sort -rn \| head` | 大部分请求都来自同一两个 IP（CDN 或反代的地址）时，所有用户共用一个限流桶，登录、刷新页面会互相挤占，要配 `TRUSTED_PROXIES`（见第六节和第 2 条） |
| 磁盘和日志 | `df -h / /var/lib/docker; du -sh <部署目录>/logs` | 使用率接近 95% 时，所有 `/v1` 请求都会被过载保护拒绝（503），见第 7 条 |

有条件再看两项：用户浏览器版本（nginx 访问日志 `awk -F'"' '{print $6}' /var/log/nginx/access.log | sort | uniq -c | sort -rn | head -30`，见第 8 条）；后台「系统设置 → 请求策略 → 会话与重试」里的「重试次数」，以及渠道是否开启了内容审查（见第 6 条）。

### 2. 跨境网络（不改代码，收益最大的一类）

**开启 BBR。** 国内到海外的线路丢包多，Linux 默认的拥塞控制一遇到丢包就大幅降速，BBR 受丢包影响小得多。在**向用户发送数据的那台服务器**上执行（海外源站；如果前面还有国内或香港的反代，两台都可以开）：

```bash
uname -r                       # 内核需 4.9 或更新
cat > /etc/sysctl.d/90-newapi-net.conf <<'CONF'
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
net.ipv4.tcp_slow_start_after_idle = 0
CONF
sysctl --system
sysctl net.ipv4.tcp_congestion_control    # 输出 bbr 即已生效
```

撤销：删除这个文件，再执行 `sysctl -w net.ipv4.tcp_congestion_control=cubic net.ipv4.tcp_slow_start_after_idle=1`。nginx 跑在容器里时，改完重启那个容器。

**开启 HTTP/2。** HTTP/1.1 下浏览器对一个站点最多同时开 6 个连接，控制台各页首次打开时同一批要下载 6–10 个 JS/CSS 文件，超过 6 个的部分要多等一个往返。nginx 1.25.1 及以上在 `server` 里写 `http2 on;`，更老的版本写 `listen 443 ssl http2;`。宝塔开启 SSL 后一般已经带 HTTP/2，用第 1 条的 curl 命令确认显示的是 `HTTP/2`。HTTP/3（QUIC）在国内运营商上常被限速，不必追求。

**两层 nginx（国内或香港反代 → 海外 nginx → new-api，见第十三节）时，外层要复用到源站的连接。** nginx 默认每个请求都对源站新建连接，跨境一次 TCP + TLS 握手要 2–3 个往返，比请求本身还慢。外层这样写：

```nginx
upstream newapi_origin {
    server <海外源站域名或IP>:443;
    keepalive 64;
}

server {
    # ……原有的 listen、ssl 配置不变……
    location / {
        proxy_pass https://newapi_origin;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host <海外源站域名>;
        proxy_ssl_server_name on;
        proxy_ssl_name <海外源站域名>;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_buffering off;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }
}
```

同时在**海外**那台的 compose 里，把外层反代的出口 IP 加进 `TRUSTED_PROXIES`，否则所有用户都会被算成这一个 IP（第六节）。

**让静态文件离用户近一些。** `/static/` 下的文件名带内容哈希，源站已经设了一年缓存（第六节），可以放心让 CDN 或外层反代缓存。本版本起源站对接受 brotli 的浏览器直接返回构建时生成的 `.br`，每种压缩格式各有自己的 ETag，所有响应都带 `Vary: Accept-Encoding`，缓存会按压缩格式分别保存，不会把 brotli 发给不支持它的客户端。外层反代缓存的写法：先在 `http {}` 里加一行（宝塔在「软件商店 → Nginx → 设置 → 配置修改」）：

```nginx
proxy_cache_path /var/cache/nginx/newapi levels=1:2 keys_zone=newapi_static:20m max_size=2g inactive=30d use_temp_path=off;
```

再在站点的 `server {}` 里加：

```nginx
location /static/ {
    proxy_pass https://newapi_origin;
    proxy_http_version 1.1;
    proxy_set_header Connection "";
    proxy_set_header Host <海外源站域名>;
    proxy_ssl_server_name on;
    proxy_ssl_name <海外源站域名>;
    proxy_cache newapi_static;
    proxy_cache_lock on;
    add_header X-Cache-Status $upstream_cache_status;
}
```

第二次访问同一个文件时，响应头里 `X-Cache-Status: HIT` 就说明命中了。只缓存 `/static/`，页面和接口不要缓存。

### 3. CDN 和服务器位置

- **国内 CDN 节点需要 ICP 备案。** 没有备案只能用香港、日本、新加坡等境外节点，或选对国内线路做了优化的服务商。
- **只让 CDN 缓存 `/static/*`。** `/` 和其他页面路径、`/api/*`、`/v1/*` 一律不缓存、不改写。不要用「缓存所有内容」「忽略源站缓存头」这类规则，否则用户会看到旧页面、旧公告，甚至别的分组的价格。
- **中转接口尽量不经过会掐断长请求的 CDN。** Cloudflare 免费、Pro、Business 套餐在源站约 100 秒没有响应时直接返回 524，非流式的长回答、画图会因此失败；流式请求要开启第十三节的「保持连接心跳」（间隔填 10 秒）。最稳妥的是给 API 单独一个不走 CDN（Cloudflare 里是「仅 DNS」灰云）的子域名，网页走 CDN。CDN 和 nginx 的压缩类型里不要包含 `text/event-stream`。
- **服务器位置。** 大部分用户在国内时，把服务器连同数据库搬到香港、日本或新加坡等对国内有优质线路（如 CN2 GIA、CMI）的机房，网页、接口、中转三类请求的往返会一起缩短，这是 CDN 做不到的。
- **预期收益。** 在实测的 2 Mbit/s、180 ms 往返条件下，只把静态文件放到近处，首次进入从约 6.9 秒降到约 1.1–1.4 秒（接口仍然跨境）。

### 4. docker-compose 建议改动

```yaml
services:
  new-api:
    # ……原有配置不变，新增下面几项……
    stop_grace_period: 60s            # 要比 SHUTDOWN_TIMEOUT_SECONDS 大 30 秒，见第四十四节
    logging:
      driver: json-file
      options:
        max-size: "50m"
        max-file: "3"
    environment:
      # ……原有变量不变，新增或修改：
      - SHUTDOWN_TIMEOUT_SECONDS=30   # 发布时最多等正在输出的回复 30 秒，见第 5 条
      - STREAMING_TIMEOUT=1800        # 单位是秒；原来的 1800000 约等于 20 天
      - REDIS_POOL_SIZE=50

  redis:
    image: redis:<主版本.次版本>      # 不要用 latest；当前版本用 docker exec redis-alpha-us redis-server --version 查
    logging:
      driver: json-file
      options:
        max-size: "20m"
        max-file: "3"
```

逐项说明：

- **日志上限。** 现在 Docker 的标准输出日志没有上限，`logs/` 里的 `oneapi-*.log` 每 100 万行换一个新文件但从不删除。磁盘到 95% 时过载保护会让所有 `/v1` 请求返回 503。`logs/` 里的旧文件可以在后台「系统设置 → 运维 → 性能」里清理，或加一条定时任务：`find <部署目录>/logs -name 'oneapi-*.log' -mtime +14 -delete`。
- **Redis 固定版本。** `latest` 会在 `docker compose pull` 时直接升到新的大版本并重启 Redis。旧版本在 Redis 重启的那几秒里所有 `/api` 请求都返回 500，打开着的控制台会跳到「糟糕！出错了」；本版本起 API 限流在 Redis 出错时临时改用本机内存计数继续限流，不再返回 500（第六节）。即使这样也建议固定版本，自己选时间升级 Redis。
- **`STREAMING_TIMEOUT`。** 它是上游两次输出之间最长允许沉默的秒数。1800000 秒等于不限制：上游卡住时请求会一直挂着，开了心跳后客户端也不会自己超时。1800（30 分钟）足够长推理用，嫌长可以改成 600。仓库里的 `deploy/docker-compose.yml` 从本版本起就是 1800；服务器上用的是部署时复制过去的那份，要自己改，改完 `docker compose up -d`，再用 `docker compose config | grep STREAMING_TIMEOUT` 核对。
- **`SQL_MAX_OPEN_CONNS`（本版本起）。** 第 1 条查到 `Connection_errors_max_connections` 大于 0，或 `Max_used_connections` 接近 `max_connections` 时，改成 `(max_connections − 20) ÷ new-api 实例数`，例如 `max_connections=151`、一个实例 → `SQL_MAX_OPEN_CONNS=130`。本版本起渠道限额改为后台刷新，连接被占满时选渠道不再排队等这个查询，可以放心调低；旧版本不要调，否则所有渠道选择都会排队等同一个查询。查不出问题就保持不变。`SQL_MAX_LIFETIME` 保持默认，不要设置（见第三十九节）。
- **Redis 超时（本版本起）。** Redis 卡住（连接还在，但不回应）时，本版本的页面和接口照样能返回，但每次调用 Redis 都要先等到超时，才改用内存计数；一个带登录态的请求要调用好几次 Redis（限流、读用户缓存等），等待会叠加。实测 Redis 完全不回应、连接串里没写超时（用默认值）时：带登录态的 `/api` 请求（控制台、使用日志等）全部返回 200，但中位数要等 11.4 秒、最长 21.3 秒；不带登录态的 `/api/status`、公告、模型广场数据中位数 4.0 秒；`/v1` 中转请求新旧版本一样，中位数约 11.5 秒。旧版本在同样情况下大多 4 秒后返回 500。能做的：
  - 连接串里没写超时时，现在默认就是短超时（连接、读、写各 1 秒，等连接 2 秒，重试 1 次），不用再写在连接串里；一次超时之后 5 秒内，能用数据库或内存代替的调用不再去问 Redis（第四十四节第 6 条）。上面的实测是改之前的默认值。
  - Redis 卡住时尽快重启 Redis（`docker compose restart redis`）。Redis 恢复后 new-api 会自动重新连上，不用重启 new-api。
  - 设了 `RATE_LIMIT_REDIS_FAILURE=reject`（恢复旧行为）或还在用旧版本时不要单独改超时：Redis 一出错就返回 500，超时调短只会让 500 来得更快。连接池大小以 `REDIS_POOL_SIZE` 为准（连接串里的 `pool_size` 不生效）。
- **`TRUSTED_PROXIES` 和页面限流。** 见第六节「发布后建议做的两件事」第 1 条；前面有 CDN 或两层反代时一定要填。前面已经有限流（CDN、WAF）时可以设 `GLOBAL_WEB_RATE_LIMIT_ENABLE=false`，否则按 compose 里的注释设 `GLOBAL_WEB_RATE_LIMIT=3000`。本版本起打开页面被页面限流拦下时，浏览器看到的是「访问过于频繁，N 秒后自动重试」的提示页，到时间自动刷新，不再是空白错误页。
- **登录与刷新登录状态的限流（本版本起）。** 旧版本里刷新登录状态和登录、两步验证、退出共用关键接口限流（每 IP 20 次 / 20 分钟），同一个 IP 20 分钟内打开页面超过约 20 次就会被登出，而且暂时无法登录（一个公司、学校或运营商出口 IP 下的用户共用这 20 次）。本版本起刷新登录状态不再计入 `CRITICAL_RATE_LIMIT`，有单独的额度：每 IP `AUTH_REFRESH_RATE_LIMIT` 次 / `AUTH_REFRESH_RATE_LIMIT_DURATION=1200` 秒，`AUTH_REFRESH_RATE_LIMIT_ENABLE` 默认跟随 `CRITICAL_RATE_LIMIT_ENABLE`（关掉关键接口限流的站点，刷新照旧不限）；刷新暂时失败时，浏览器里有登录记录（服务器写的 `new_api_has_session` Cookie）就显示「暂时无法恢复登录状态」并可重试，不再直接退出登录；没有登录记录的访客照旧去登录页。不设 `AUTH_REFRESH_RATE_LIMIT` 时默认 300 次；`CRITICAL_RATE_LIMIT` 原来调得更大的站点（折算到刷新的窗口超过 300 次，例如 `CRITICAL_RATE_LIMIT=1000`，或 `CRITICAL_RATE_LIMIT_DURATION=60` 时 20 分钟可达 400 次），刷新沿用折算后的次数，不会比升级前少，启动日志里有一行说明；设了 `AUTH_REFRESH_RATE_LIMIT` 就按设的值。以前为此临时加的 `CRITICAL_RATE_LIMIT=60` 升级后可以删掉（它让同一 IP 的密码尝试也放宽到 60 次 / 20 分钟；按账号的登录锁定仍然有效，见第十九节）；删掉或调小 `CRITICAL_RATE_LIMIT` 后，刷新的额度随之回到 300 次（除非设了 `AUTH_REFRESH_RATE_LIMIT`）。很多用户共用一个出口 IP 时如果仍然出现刷新被限流，先确认 `TRUSTED_PROXIES`，再酌情调大 `AUTH_REFRESH_RATE_LIMIT`。

### 5. 发布、重启时少报错

new-api 启动完成之前端口不响应，前面的 nginx 返回 502。表结构没变时启动只要约 60 次数据库往返，更新后的第一次要检查全部表，约 900 次、16 张表同时查（见第四十七节）。往返 40 毫秒时实测：

| 启动 | 以前 | 现在 |
|---|---|---|
| 普通重启 | 78 秒 | 2 秒 |
| 更新后的第一次 | 78 秒 | 7 秒 |

停止旧容器时，new-api 先关掉端口，再等正在进行的请求（主要是流式回复）结束，最多等 `SHUTDOWN_TIMEOUT_SECONDS`（默认 120 秒）；而 Docker 默认只给 10 秒，到时直接强杀。所以每次发布的不可用时间大约是「等待时间 + 启动时间」。

- 先 `docker compose pull`，再 `docker compose up -d`，不要让 `up` 现场下载镜像。
- 选用户少的时段发布。发布后执行 `docker compose logs --no-log-prefix new-api | grep 'ready in'`，看到的时间就是这次的启动停机时间。
- `SHUTDOWN_TIMEOUT_SECONDS` 是一个取舍：调大，发布时少打断正在生成的长回复，但这段时间里新请求全部失败；调小，发布快，但超过这个时间还没结束的回复会被打断（「生成一半报错」）。上面的 30 秒适合以普通聊天为主的站；以长推理、长代码输出为主的站可以设 60–110，同时把 `stop_grace_period` 设为 90s–140s。**`stop_grace_period` 要比它大 30 秒**，否则 Docker 可能在 new-api 保存数据之前强杀：收到停止信号后马上写一次批量更新里还没写进数据库的额度变化，等待期间每 2 秒再写，最后再写一次（第四十四节），日志里有一行「退出前写入批量更新中尚未落库的额度变化」（英文日志 `flushing batched quota updates before exit`）；被强杀时，最后一次没写完的用量会丢失。
- 数据库往返超过 5 ms 时，最有效的办法是把数据库和应用放到同一机房。想做到发布完全不停机，需要跑两个 new-api 实例、由 nginx 在两者之间切换，这要单独规划。

### 6. 中转（API 调用）少报错

- **重试和备用渠道。** 后台「系统设置 → 请求策略 → 会话与重试」里的「重试次数」默认是 0，上游偶发的 5xx、429 会直接报给用户。同一模型有备用渠道时设为 1–2（实测换渠道只多花约 1 毫秒）；「渠道健康」里可以开启「重复失败时自动禁用渠道」。
- **上游卡住不回应。** `RELAY_RESPONSE_HEADER_TIMEOUT` 默认 1800 秒：上游接受了连接却一直不回响应头时，请求会一直挂着，也不会换渠道。开了重试、有备用渠道时可以设为 300。注意非流式的长推理、画图可能要几分钟才返回第一个字节，设太小会误杀。
- **长请求保活。** 按第十三节开启「保持连接心跳」，间隔填 10 秒。
- **内容审查。** 渠道开启外部内容审查（第十八节）时，每个请求要先等审查接口返回才发往上游，首字会晚一个审查往返。
- **数据库位置。** 实测（单个非流式中转请求的中位数）：应用和数据库在同一台机器时新旧版本都约 3 ms；数据库往返增加 2 ms 时，旧版本 15.6 ms，本版本 7.4 ms；增加 10 ms 时，旧版本 57.8 ms，本版本 24.4 ms，8 个并发时每秒能处理的请求从 131 个增加到 301 个。本版本起写使用日志少了 3 次数据库往返，数据库越远省得越多；但每个请求仍要等好几个往返，能放同一机房就放同一机房（第 5 条）。

### 7. 过载保护（突然「全部 503」时先看这里）

后台「系统设置 → 运维 → 性能」里的性能监控默认开启：CPU 90%、内存 90%、磁盘 95%，连续超过阈值时**所有 `/v1` 请求返回 503**（网页和控制台不受影响）。1.0 起，等磁盘的时间不算 CPU 占用，磁盘慢时不会误判。磁盘按容器临时目录所在的分区算，一般就是 Docker 所在的磁盘，日志写满磁盘是最常见的原因（第 4 条）。容器没有设 CPU、内存上限时按整台机器算，同机的其他程序也会触发。

### 8. 老浏览器

当前前端支持 Chrome / Edge 107 及以上、Firefox 104 及以上、Safari 16 及以上（iOS 16）。旧版本里更老的浏览器（例如 iOS 15 上的微信内置浏览器、很旧的安卓 WebView）会白屏；本版本起会显示「浏览器版本过低，请升级或换用系统浏览器打开」的提示。如果第 1 条的访问日志里这类用户较多，再考虑放宽兼容范围（会增加一些下载体积）。

### 9. 这次更新改了什么、新增了哪些设置

**新增的环境变量**（都有默认值，不设就是下面的默认行为）：

| 变量 | 默认 | 作用 |
|---|---|---|
| `AUTH_REFRESH_RATE_LIMIT_ENABLE` | 跟随 `CRITICAL_RATE_LIMIT_ENABLE`（默认开） | 刷新登录状态（`POST /api/user/auth/refresh`）是否限流 |
| `AUTH_REFRESH_RATE_LIMIT` | `300`；`CRITICAL_RATE_LIMIT` 折算到刷新窗口后更多时取它 | 每个 IP 在一个窗口内最多刷新多少次。刷新不再计入 `CRITICAL_RATE_LIMIT`，原来把它调到超过 300 次 / 20 分钟的站点不设这个变量也不会变少（见第 4 条）；不是正数时用默认值 |
| `AUTH_REFRESH_RATE_LIMIT_DURATION` | `1200`（秒） | 刷新限流的窗口；不要超过 1200（内存计数 20 分钟不活动就清掉） |
| `RATE_LIMIT_REDIS_FAILURE` | `memory` | Redis 出错时 API 层、按用户的限流和令牌自己的速率限制（第三十六节）怎么办：`memory` 临时改用本机内存计数继续限流；`reject` 恢复旧行为，直接返回 500。页面和静态文件的限流不受影响，Redis 出错时照旧放行 |

**行为变化**（除前两项是有意改变的默认行为外，其余对用户可见的功能不变）：

- 刷新登录状态单独限流（见第 4 条）；刷新暂时失败时不再直接退出登录，限流提示按界面语言显示并说明等待秒数。
- Redis 出错时 API 限流改用内存计数，不再整站返回 500（第六节）；多节点时每个节点各自计数，等于暂时放宽到 N 倍；日志每个限流器最多 10 秒一条「限流检查失败，改用内存限流」。
- 停机前写入批量更新中尚未落库的额度变化（第 5 条）。
- 写使用日志不再包一层事务（每个中转请求少 3 次数据库往返；日志库是 ClickHouse 时照旧走事务，它的写入要在事务提交时才真正发出）；渠道限额改为后台刷新，选渠道不再等数据库查询。
- 排行榜同一时间只构建一次，缓存过期后先返回旧数据、后台重建（见第四十六节）。
- 「可用模型」列表（令牌、操练场等处）和后台定价问题检查改读内存渠道缓存（开启内存缓存时；内容和顺序与上次渠道缓存刷新时的数据库一致，渠道改动后几秒内随渠道缓存一起刷新；渠道因请求失败被自动禁用时，只由它提供的模型立即从列表里去掉，和选渠道一致），不再每个分组查一次数据库。
- 页面限流返回自动重试的提示页（第 4 条）；静态文件提供 brotli 版本（第 2 条）。
- 前端：首屏先显示启动外壳，不再长时间白屏（应用样式表放在启动外壳之后，样式文件很慢或卡住时外壳也照常显示，样式到了才渲染应用，不会出现无样式的页面）；老浏览器提示（第 8 条）；可选面板加载失败时就地显示错误，不再整页跳到错误页；使用日志加载失败时显示「加载日志失败」、原因和「重试」按钮，不再显示「未找到日志」（网络错误、代理返回的 502/503/504、429 和接口返回的失败原因都在这里显示，数据库出错时接口返回的也是失败原因；只有日志接口直接返回 HTTP 500 时，照旧在重试几次后跳到错误页）；返回的访客先看到上次缓存的首页自定义内容，再在后台刷新；设置了 `UMAMI_WEBSITE_ID` 时统计脚本改为 `async` 加载，统计站点很慢或连不上时不再拖住页面启动。
- 前端下载更少：生产构建的英文语言包去掉键和值相同的条目，KaTeX/marked 只在显示 Markdown 时下载，钱包页不再下载整个图标包。每个页面首次打开都要下载的入口脚本和样式从约 931 KB（gzip）降到约 657 KB（brotli）；首页、模型广场、登录页和控制台常用页首次打开下载的静态文件少约 29%–34%，钱包页少约 74%。数据看板的图表分块在悬停链接和概览页空闲时提前下载（概览页因此会在后台多下载约 0.5 MB），页面切换去掉了模糊滤镜，使用日志每行只解析一次附加信息。
- 构建：前端构建结束时多一步 brotli 预压缩（约 30 秒），`web/dist`、二进制和镜像各大约多 16 MB；Dockerfile 不变。
- 第二批（只改前端，没有新增环境变量）：系统设置的代码不再打进入口，模型广场的详情抽屉、性能图表和代码示例、渠道列表的弹窗和抽屉都在第一次打开时才下载（第六节），第一次打开时会先显示骨架屏或「加载中...」；构建版本号写进 `index.html`，只改了个别页面的发布之后老用户只需重新下载约 19 KB 的 runtime 和改动的页面；控制台页面共用的界面组件和数据表格各自成一个文件，切换控制台页面时不再重复下载。登录页和注册页显示 2 秒后、浏览器空闲时，提前下载登录后要进入的页面（`redirect` 指向的本站页面，没有就是数据看板）的代码，进入数据看板时登录页实测下载约 0.29 MB（7 个文件，实际传输的 brotli 字节），注册页约 0.25 MB（按构建产物计算，它自己已经下载了其中一个文件）；只下载代码，不发接口请求，省流量模式和 2G 网络下不下载。实测（2 Mbit/s 网络）在登录页停留约 5 秒再登录时，登录后不用再下载代码，从点击登录到数据看板显示约 0.35 秒（旧版本约 0.83 秒）；停留不到 2 秒就登录（例如浏览器已经自动填好密码），或在省流量模式、2G 网络下，这一步要先下载这些文件，约 1.7 秒（旧版本约 0.8 秒；2G 只模拟了浏览器报告的网络类型，网速仍是 2 Mbit/s，真实的 2G 网络下这一步会慢得多），不过直接打开的登录页本身快约 1.5 秒，从打开登录页算起仍比旧版本快约 0.5 秒（从首页点进登录页的情况没有实测）。模型广场和模型详情页加载价格失败时显示原因和「重试」，不再显示「总计 0 个」或「未找到模型」；价格接口出错时，用到价格的其他页面（使用日志、系统设置）也不再跳到错误页，只提示错误。`/api/status` 出错（例如 500、502）时，模型广场不再把访客送回首页，而是按浏览器里记下的上次站点状态决定能否进入，没有记下的就按默认设置（开放、不要求登录），数据照旧由后端检查权限。`/api/status` 卡住不返回时，以前模型广场一直出不来；现在整页打开要先等根路由的 8 秒、再等模型广场守卫的 3 秒（实测约 15 秒后显示列表），然后同样按上次的站点状态或默认设置决定，从站内其他页面进入模型广场时最多等守卫的 3 秒；记下的站点状态不会缩短这段等待。未登录访客打开模型广场时价格接口返回 401（要求登录）就转到登录页，返回 403（未开放）就回首页，不再先尝试刷新登录状态、弹「会话已过期！」；已登录用户的登录状态一时刷新不上（例如刷新接口限流或服务重启）时，模型广场显示加载失败和「重试」，已显示的列表保留，不会跳到登录页又被送回。按需加载的部分（模型广场的详情抽屉、性能图表和代码示例，渠道列表的弹窗和编辑抽屉）的某个文件第一次加载失败（例如网络中断）时，和路由页面一样整页自动刷新一次（每个标签页、每个文件一次；真断网时这次刷新会停在浏览器的断网提示页）；本标签页已经为这个文件自动刷新过、再次失败时才在原处处理：详情抽屉和性能图表显示「重试」，代码示例不提示、显示不带高亮的代码，渠道列表的弹窗和编辑抽屉关闭并弹出提示（提示里只有「刷新页面」）；之后再次打开（或点「重试」）会重新下载。

**回滚：** 没有数据库结构变化，新增的环境变量旧版本会忽略。只撤掉第二批时，把 `deploy/.env` 里的 `NEW_API_TAG` 改成第一批合并后的镜像 `52bd1eb`，再 `docker compose up -d`（见第四节），其他设置都不用动，「第二批」那一项的变化回到旧样子（例如 `/api/status` 出错时模型广场又把访客送回首页）。回到第一批之前的版本时，上面所有行为变化都回到旧样子（例如 Redis 出错时又返回 500，刷新登录状态又和登录共用额度），按上面几条改过的下面三项是第一批的设置，这时要一起改回：
- 升级后删掉的 `CRITICAL_RATE_LIMIT=60` 加回去：旧版本里刷新登录状态又和登录共用每 IP 20 次 / 20 分钟，同一 IP 约 20 次整页打开就会被退出登录。
- `REDIS_CONN_STRING` 去掉短超时：旧版本 Redis 一出错就返回 500，超时调短只会让 500 来得更快。
- 调低过的 `SQL_MAX_OPEN_CONNS` 改回原来的值：旧版本调低后，连接被占满时所有渠道选择都会排队等同一个查询。

---

## 二十一、使用日志：总数超过 1 万条时显示「10000+」

**用户看到什么：** 使用日志页（管理员看全部日志，普通用户看自己的日志）分页栏的「总计」，在符合条件的日志超过 1 万条时显示「10,000+」（千位分隔符跟浏览器的语言走）；手机端的页码显示成「1 / 500+」这样的下限（每页 20 条时）。1 万条及以下（含正好 1 万条）仍显示准确条数，翻页和以前完全一样。

**为什么：** 以前每次打开或翻页，服务器都要把符合条件的日志全部数一遍（普通用户是所选时间范围内自己的日志，管理员是所有人的日志）。日志表大了以后这一步要几百毫秒到几秒，并发时更慢；用户日志原来那个「最多数 1 万条」并没有生效（`LIMIT` 加在了计数结果那一行上）。现在最多只数 10001 条（`SELECT count(*) FROM (SELECT 1 FROM logs WHERE … LIMIT 10001)`），SQLite、MySQL、PostgreSQL 和 ClickHouse 日志库用的是同一条查询。本机约 30 万行日志的测试库上（MySQL 8.0，单个请求）：一个用户 30 天内约 15 万条日志，原来光计数就要 169 ms，现在计数加取一页共 14 ms；管理员看 30 天内的全部日志（约 30 万条），从 33 ms 降到 3 ms。筛选后不到 1 万条、但这个用户的日志很多时（例如只看错误日志），计数仍要把这个用户的日志过一遍，速度和以前一样。

**超过 1 万条以后怎么翻页：**
- 「下一页」照常可用，可以一直翻到 1 万条以后；翻回来的一页不满（例如每页 100 条只回来 37 条）就是最后一页，「下一页」变灰。
- 总页数不知道，所以这时「最后一页」按钮（»）不可用；页码里最后那个数字只是目前已知的页数（每页 100 条时一开始是 100，翻过去以后会跟着往后加）。
- 点「下一页」翻到第几百页也一样快：从上一页的最后一条接着查（第四十八节）。直接打开很靠后的页码会慢一些，数据库要跳过前面的行。
- 总条数正好是每页条数的整数倍时，在最后一页点「下一页」会取回一页空白，页面随即回到这最后一页，「下一页」变灰。
- 打开的页在最后一页之后（例如打开旧链接、在第 2000 页从「全部」切到「仅自己」、日志被清理以后），会回到第 1 页，列表超过 1 万条和不超过 1 万条（显示准确条数）时都一样。升级前遇到这种情况，标签页会卡住（不论列表有多少条），这次一并修好。
- 每页最多 100 条：链接里的 `pageSize` 超过 100 时按 100 条显示（服务器本来就最多返回 100 条）。
- 想看准确条数或更早的日志：缩小时间范围，或加上用户名、模型、令牌、类型等筛选条件，让结果不超过 1 万条。

**不变的：** 导出日志（导出全部符合条件的日志，不受 1 万条限制）、统计（额度、RPM、TPM）。任务日志和绘图日志的列表从第四十八节起也最多数到 1 万条。总数现在在列表显示以后才数，见第四十八节。

**接口：** `GET /api/log/` 和 `GET /api/log/self` 的 `data` 里多了 `total_capped`（布尔值）。为 `true` 时 `total` 是 10000，意思是「至少 10000 条」；为 `false` 时 `total` 是准确条数。自己写脚本按 `total` 算总页数的，要先看这个字段（翻页参数 `p` 可以超过按 `total` 算出的页数）。`p` 或 `page_size` 小于 1 时按默认值（第 1 页、每页 10 条）；以前负数的 `page_size` 会让列表查询不带 `LIMIT`，一次返回全部符合条件的日志。

**升级与回滚：** 没有数据库结构变化，也没有新的设置项。回滚到旧版本即恢复原来的精确计数（以及原来的速度）。

---

## 二十二、重启或更新后保持用户登录

**是什么：** 以前每次重启或更新容器，所有用户（包括 root）都会被强制退出登录。原因是没有设置 `SESSION_SECRET` 时，登录用的签名密钥每次启动都随机生成，旧的登录凭证随之失效；本仓库的 `deploy/docker-compose.yml` 以前也没有传 `SESSION_SECRET`。现在新增开关「重启或更新后保持用户登录」，**默认开**：第一次启动时生成一把随机密钥（32 字节）保存在数据库里，之后每次启动都用这一把，重启和更新不再让用户退出登录。

**位置：** 系统设置 → 身份验证 → 基本身份验证 → 「重启或更新后保持用户登录」（第一项），只有 root 能看到和修改。**改动在下次重启时生效**（保存后当前运行不变），开关下方会提示下次重启会发生什么。

| 情况 | 下次重启时 |
|---|---|
| 开着（默认），没有设置 `SESSION_SECRET` | 用户保持登录 |
| 关着 | 所有用户都会被退出登录，之后每次重启都会；同时删除数据库里保存的密钥，以后再打开会换一把新密钥（打开后的第一次重启还会退出一次） |
| 设置了 `SESSION_SECRET` | 以 `SESSION_SECRET` 为准：只要它不变，用户保持登录。开关变灰，显示「由环境变量 SESSION_SECRET 固定，此开关不生效」；数据库里保存的密钥会被删除 |

**升级说明：**
- **第一次升级到这个版本时，所有用户还会被退出一次**（旧版本的随机密钥没有保存下来，没法沿用），之后的重启和更新不再退出。
- 数据库新增 `server_secrets` 表（启动时自动创建，只有一行 `session_secret`），没有其他结构变化。多节点时先升级主节点（只有主节点建表）。
- `deploy/docker-compose.yml` 现在透传 `SESSION_SECRET`（`deploy/.env` 里不写或留空就是没设置）。不用 `SESSION_SECRET`（默认）时服务器上的旧 compose 文件照常能用；要用它时，先按下面「设置或更换 `SESSION_SECRET`」在服务器的 compose 文件里加上那一行。原来在别处给容器设置过 `SESSION_SECRET` 的，把同一个值写进 `deploy/.env`，否则切换后所有用户要重新登录一次。
- 没有设置 `CRYPTO_SECRET` 时，加密密钥跟随登录签名密钥，所以开关开着时，发给 OpenAI 的用户安全标识（第十八节）和任务结果下载链接在重启后也保持不变。审计里的「输入内容指纹」（第十九节）例外：指纹对应的常常是输错位置的密码，密钥不能和指纹放在同一个数据库里，所以不用这把密钥；没有设置 `CRYPTO_SECRET` 和 `SESSION_SECRET` 时，指纹密钥照旧每次启动随机生成，重启前后的指纹对不上。

**想让所有人立即退出登录（例如怀疑登录被盗用）：**
- 只退出一次、之后照常保持登录：删除保存的密钥再重启，启动时会生成一把新的。三种数据库都是同一句：`DELETE FROM server_secrets WHERE name = 'session_secret';`，然后 `docker compose restart new-api`（多节点要重启所有节点）。
- 设置了 `SESSION_SECRET` 的：在 `deploy/.env` 里换一个新值，再执行 `docker compose up -d`。不能用 `docker compose restart`，它不会读新值（见下面「设置或更换 `SESSION_SECRET`」）。
- 关掉开关再重启也会让所有人退出，但之后每次重启都会退出，直到重新打开（重新打开后的第一次重启还会再退出一次）。

没有设置 `CRYPTO_SECRET` 时，加密密钥就是登录签名密钥，所以上面三种做法都会同时换掉加密密钥：之前发出的任务结果（视频、图片）下载链接失效（返回 404，客户端要重新查询任务拿新链接），发给 OpenAI 的用户安全标识也全部改变（第十八节）；开关关着时每次重启都是这样（和以前一样）。想让换登录密钥不影响这两样，事先在 `deploy/.env` 里设置一次 `CRYPTO_SECRET`（第十八节），再执行 `docker compose up -d`（compose 文件里要有 `CRYPTO_SECRET` 那一行，见下面「设置或更换 `SESSION_SECRET`」第 1 条）；第一次设置时这两样也会变一次，之后就不再跟着登录密钥变。

这三种做法都只让网页登录失效：用户创建的「访问令牌」和 `sk-` 令牌照常能用，改密码也不会让「访问令牌」失效。怀疑账号被盗用时，还要在这个账号里检查并删除可疑的「访问令牌」和 `sk-` 令牌（管理员也可以先禁用这个用户），并看看有没有多出来的管理员。

**设置或更换 `SESSION_SECRET`：**
1. 服务器上的 compose 文件里，`new-api` 的 `environment` 下要有 `- SESSION_SECRET=${SESSION_SECRET:-}` 这一行。按第三节只执行 `docker compose pull` 更新的服务器上还是旧文件，没有这一行，`.env` 里的值传不进容器，也没有任何提示：手动加上这一行。不要把整份文件换成仓库里的 `deploy/docker-compose.yml`：服务器上的这份可能按第二十节第 4 条改过（`stop_grace_period`、`SHUTDOWN_TIMEOUT_SECONDS`、日志上限、`TRUSTED_PROXIES` 等），整份覆盖会把这些改动丢掉。用 `git clone` 部署、没改过这个文件的，也可以在仓库目录里 `git pull`。要设置 `CRYPTO_SECRET` 的也一样，文件里要有 `- CRYPTO_SECRET=${CRYPTO_SECRET:-}`（2026-11-20 之前复制的 compose 文件里没有）。
2. 改好 `deploy/.env` 后执行 `docker compose up -d`，它会用新的 `.env` 重建容器（多节点要在每个节点上都做）。`docker compose restart` 不会重新读取 `.env`，容器里还是旧值，而且没有任何提示。
3. 确认生效：`docker compose logs new-api | grep SESSION_SECRET` 能看到 `SESSION_SECRET is set`（中文日志「已设置 SESSION_SECRET」）；设置页的开关变灰，显示「由环境变量 SESSION_SECRET 固定，此开关不生效」。换了新值时，之前登录的浏览器都要重新登录（可以事先在另一个浏览器里登录一个账号，换完后刷新它来确认）。

**安全提示：** 开关开着、又没有设置 `SESSION_SECRET` 时，登录签名密钥保存在数据库里。拿到数据库副本或备份的人，可以冒充当时已登录（30 天内登录、还没有退出）的任何用户，包括 root，直接进入控制台。开了两步验证也挡不住：两步验证的密钥明文存在同一个数据库里，这个人能算出验证码，通过查看渠道密钥、创建访问令牌这类操作前的二次验证（访问令牌在退出登录后仍然有效）。没有设置 `CRYPTO_SECRET` 时，加密密钥也是这把密钥，所以这个人还能伪造任务结果（视频、图片）的下载链接；Redis 里登录会话、用户和令牌缓存的防篡改校验也用这把密钥：拿到数据库副本、又能改写 Redis 的人，可以伪造缓存，冒充任何用户，包括当时没有登录的 root（本仓库 compose 里的 Redis 没有对外端口）。设置一次 `CRYPTO_SECRET`（第十八节）后，下载链接和这个校验都不再用这把密钥。审计里的「输入内容指纹」不用这把密钥，拿到数据库副本也没法核对（第十九节）。数据库里本来就有渠道密钥和用户的 `sk-` 令牌，备份本来就要和数据库同样保护（不要放在公开的地方，存放和传输时加密）。新建密钥时写入的值也在数据库自己的日志里：MySQL 8 默认开着的 binlog、PostgreSQL 的 WAL（包括归档）里都有，要和备份一样保护。不想把这把密钥放进数据库，就在 `deploy/.env` 里设置 `SESSION_SECRET`（`openssl rand -hex 32` 生成，设好后不要再改；第一次设置会让所有用户退出一次），步骤和确认方法见上面「设置或更换 `SESSION_SECRET`」：只改 `.env` 再 `docker compose restart` 不会生效。备份可能泄露时，按上面的办法换一把新密钥。这把密钥不会出现在 new-api 的日志、接口（包括 `GET /api/option`）、审计和多节点的设置同步里；设置页只显示它来自哪里（环境变量、数据库或随机）。

**多节点：** 所有节点连同一个数据库时，自动共用数据库里的这一把密钥，在一个节点登录后换到其他节点也有效（以前没设 `SESSION_SECRET` 的多节点部署做不到）；几个节点同时第一次启动也只会生成一把。也可以给所有节点设置相同的 `SESSION_SECRET`，但不要一部分节点设置、一部分不设置。改了开关之后要把所有节点都重启。

**启动时读写数据库失败：** 服务照常启动，这次用随机密钥（和以前一样：之前登录的用户要重新登录，这次启动后登录的用户在下次重启后也要再登录一次）。日志里有一行 `keep users signed in after restarts: could not load the login signing key (…)`（`DEFAULT_LANGUAGE=zh-CN` 时是「重启或更新后保持用户登录：无法读取或保存登录签名密钥（…）…」）。这一行写在错误输出里，行首和其他系统日志一样是 `[SYS]`，没有 ERROR 字样，要按上面这段文字搜；括号里只有数据库的错误码，例如表还没建好时是 `mysql error 1146`、`postgres error SQLSTATE 42P01` 或 `sqlite error 1`。设置页的开关下方提示「本次启动没有使用保存的密钥」。数据库恢复后再重启一次即可。日志里不会打印密钥。

**回滚：** 旧版本不认识这个开关和 `server_secrets` 表，表留在库里没有影响。没有设置 `SESSION_SECRET` 时，回滚那一次和旧版本之后的每次重启都会让所有用户退出登录；设置了 `SESSION_SECRET` 时（服务器的 compose 文件里已有那一行，回滚只改 `NEW_API_TAG`），旧版本也用它，回滚和之后的重启都不会让用户退出。没有设置 `SESSION_SECRET` 时，之后再升级回来会继续用表里原来那把密钥：回滚之前登录、还没过期也没退出的会话会恢复有效；不希望这样，就在升级回来之前执行上面的 `DELETE`。从备份恢复数据库也是这样：备份时还有效的会话（登录后 30 天内、当时还没有退出）会和备份里的密钥一起回来（设置了 `SESSION_SECRET` 时，只要它没变也一样），备份之后做过的退出登录和吊销都会丢失。因为安全问题恢复备份时，恢复后按上面「想让所有人立即退出登录」的办法换一把新密钥。

**排查：** 重启后用户还是被退出：
1. 是不是第一次升级到这个版本（会退出一次）。
2. 看开关下方的提示：「已保存为关闭」→ 打开并保存，下次重启后生效；「由环境变量 SESSION_SECRET 固定」→ 确认每次启动 `deploy/.env` 里的 `SESSION_SECRET` 都没变；「本次启动没有使用保存的密钥」→ 在启动日志里找 `could not load the login signing key`（中文日志「无法读取或保存登录签名密钥」）那一行，看括号里的数据库错误码。
3. 启动日志：`docker compose logs new-api | grep -iE 'signing key|SESSION_SECRET'`（中文日志搜「登录签名密钥」或 `SESSION_SECRET`）。正常时是 `using the login signing key kept in the database`（「使用数据库里保存的登录签名密钥」），第一次是 `saved a new login signing key in the database`。
4. 查数据库里有没有这一行（只查这两列，不要查 `value`，也不要把它贴到任何地方）：`SELECT name, created_at FROM server_secrets;`。日志说密钥无效（`the kept login signing key is invalid`）时，执行上面的 `DELETE` 再重启。
5. 多节点：所有节点都已升级并重启；`SESSION_SECRET` 要么都设成同一个值，要么都不设。

### 手机放一会儿再打开又要重新登录（refresh_reuse）

**现象：** 没有重启也没有更新，用户把页面放一会儿再打开（多见于手机），又回到登录页。

**原因：** 网页每次打开都会用登录 Cookie 换一个新的（刷新令牌轮换）。响应在路上丢了，或者浏览器在新 Cookie 写到磁盘之前就被系统结束（手机上常见），下次打开时带的还是上一个 Cookie。旧版本把「上一个 Cookie 隔了 30 秒以上又出现」当成被盗用，直接吊销会话。另外，刷新时数据库连接出错，旧版本也会清掉还有效的登录 Cookie。

**现在的规则：**

| 浏览器带来的 Cookie | 处理 |
|---|---|
| 当前的 | 照常登录；90 秒内重复打开不再换新的 |
| 上一个 | 照常登录，把丢掉的那个再发一次，隔多久都行（会话从登录起最长 30 天不变）。用户在这个会话里改过密码、2FA 或通行密钥之后，之前的上一个 Cookie 立即失效 |
| 更早的（落后两次或更多） | 说明有两处在用同一个会话（可能是被盗用）：吊销会话，两边都要重新登录 |
| 认不出的 | 拒绝，不影响原来的会话 |
| 刷新时数据库出错 | 返回 500，Cookie 保留，页面可以重试 |

页面只靠 Cookie 退出登录、带的又是上一个或更早的 Cookie 时，现在也能真正结束会话（以前上一个超过 30 秒的和更早的，页面显示已退出，会话其实还在）；更早的按 `refresh_reuse` 记录。完整规则见 `docs/authentication.md` 的「浏览器接口」。

**安全上的取舍：** 偷到上一个 Cookie 的人，在用户的浏览器下一次换新 Cookie 之前都能用它（以前是 30 秒）；他如果有意每分钟左右用一次，浏览器就一直不会换新的，两个 Cookie 都能用到会话到期。两处轮流刷新、谁也不落后两次时发现不了。反过来，更早的旧 Cookie 现在会吊销会话，以前只是拒绝。把网页添加到主屏幕、克隆手机或从备份恢复，也会让两处共用一个会话：其中一处落后两次或更多时，两处都要重新登录一次，之后互不影响。怀疑被盗用时，让用户在「登录会话」里退出那个会话，或按上面「想让所有人立即退出登录」处理。

**升级：** 没有数据库结构变化，也没有新设置，多节点先升级哪个都行。最后一个旧节点换掉之前，请求落到旧节点上的用户仍可能被退出。已经被吊销的会话不会恢复，这些用户要再登录一次。

**怎么看效果：**
- 按原因统计被吊销的会话（把 `<Unix 秒>` 换成升级完成的时间）：`SELECT revoked_reason, COUNT(*) FROM user_sessions WHERE revoked_at > <Unix 秒> GROUP BY revoked_reason;`。`refresh_reuse` 应该明显减少。被吊销的会话默认只保留 7 天（`USER_SESSION_REVOKED_RETENTION_DAYS`），要和升级前比较的话，升级前先查一次。
- `docker compose logs new-api | grep -E 'did not keep the refresh token|客户端没有存下'`：一般每一行是一次以前会被退出、现在保持登录的打开，写着来源 IP。同一个会话编号隔一两分钟就出现一行、一直不停，或者来源 IP 不是这个用户平时用的，就很可疑：可能有人拿着偷来的 Cookie 在用，让用户在「登录会话」里退出那个会话。
- `docker compose logs new-api | grep -E 'revoked \(refresh_reuse\)|已吊销（refresh_reuse）'`：还在被吊销的会话，包括用更早的 Cookie 退出登录的，写着旧 Cookie 落后几次和来源 IP。日志只写会话编号的前 8 位，不写任何令牌。
- `docker compose logs new-api | grep -E 'auth session internal error|登录会话接口内部错误'`：刷新时数据库出错的次数和原因。以前这类退出没有任何记录，也不计入 `refresh_reuse`。

**回滚：** 换回上一个镜像即可，没有要清理的东西；旧规则随之恢复。

**这次没有解决的：** 刷新本身很慢（几秒到几十秒）是数据库连接的问题。这里只减少了每次刷新的数据库往返：不用 Redis 时从 9 次到 6 次，用 Redis 时从 6 次到 4 次。

---

## 二十三、NovelAI 渠道

NovelAI 渠道（类型 64）的功能说明放在这一节。

### NovelAI 价格表（按实际操作计费）

**是什么：** 系统设置 → 计费 →「NovelAI 价格」，一张全站共用的价格表，**默认开启**。开启时，NovelAI 渠道处理的请求、以及任何渠道上 `nai-diffusion-*` 模型（含 inpainting）的请求，都按这张表计费，**不再用模型自己的价格**（按次、倍率、表达式都一样被替换），和其他模型一样从用户余额（钱包或订阅）扣，分组倍率照常生效。关闭后 `nai-*` 按模型自己的价格计费；账号只在渠道开了「Anlas 用完时改用不花 Anlas 的出图」或请求只用非 Anlas 额度时读取；HD 改为按需、Anlas 用完时返回 503 提示（见下面几小节）与价格表开关无关。

**价格表（默认值，单位元；保存后按美元存储，和模型价格一样，控制台按站点币种显示）：**

| 项目 | 默认 | 含义 |
|---|---|---|
| 普通图（unlimited_image） | 0.02 | V4.5 / V4 / V3 / Furry 在基础规格内的一张图（V5 Curated 的局部重绘实际跑在 V4.5 Curated inpainting 上，也按这个价） |
| V5 Medium 图（v5_medium_image） | 0.06 | V5 Full Medium 基础规格内一张图（≤14 步、不带精准参考） |
| V5 图（v5_image） | 0.10 | V5 Full / Curated 基础规格内一张图，≤23 步；V5 Full Medium 15–23 步，或带精准参考且 ≤23 步时也按这一档 |
| V5 长步数图（v5_long_image） | 0.12 | V5 Full / Curated / Full Medium 基础规格内一张图，24–28 步；没写步数的请求按 28 步，但聊天和 OpenAI 图片接口发的 V5 Full Medium 固定 14 步 |
| 精准参考（precise_reference） | 0.12 | 每张参考图 × 每张生成的图 |
| 放大（upscale） | 0.09 | 每次实际完成的 2 倍放大 |
| Anlas（anlas） | 0.0225 | 其他一切花 Anlas 的部分，每 Anlas |
| 最低分组倍率（min_group_ratio） | 0.8 | 分组倍率低于它时按它算；倍率正好为 0 的分组（明确设为免费）仍然免费 |
| 基础规格内的图生图按图片价（edits_free_on_opus） | 开 | 关掉后基础规格内的图生图、局部重绘也按 Anlas 计费 |

默认值的来由：前四项、精准参考、放大是运营给的价格；0.0225 元/Anlas 正好还原运营表里按 Anlas 计价的几行（15→0.34、26→0.585≈0.59、45→1.01、35→0.79），按 0.8 的最低分组倍率打折后正好等于（不低于）Anlas 最贵的可信成本（2000 Anlas 包原价，约 0.018 元/Anlas）：在最低分组倍率上这一项没有余量。从未保存过时，价格是这些元数按站点的「美元汇率」（`USDExchangeRate`）换算的美元，所以人民币站点显示的正好是上面的数；保存一次后就固定为保存的美元值，之后改汇率不再跟着变。保存时校验：每项大于 0、单项不超过 5 美元、每 Anlas 不超过 0.5 美元，最低分组倍率在 0 到 1 之间。

**一次请求怎么算：** 按**实际发给 NovelAI 的请求**（参数覆盖、请求处理插件、基础规格改写之后）和**实际完成的工作**计费：

- 账号是有效的 Opus（tier 3），图不超过 1,048,576 像素（1024×1024）、不超过 28 步、没开 Enhance Max，V5 模型还要求账号的 V5 非 Anlas 额度没用完：这次调用的**第一张图**按上面对应的图片价（普通图 / V5 Medium / V5 / V5 长步数）；同一次调用的其他图按 Anlas 计。
- 其他情况（超过 1 MP、超过 28 步、Enhance Max、V5 非 Anlas 额度用完、不是 Opus 或读不到账号）每张图都按 Anlas：NovelAI 网页端的公式（与 `relay/channel/novelai/enhance.go` 的 `imageAnlas` 相同；V5 ×1.5，图生图乘强度，V3 开 SMEA ×1.2、SMEA 加 DYN ×1.4；V5 Full Medium 固定跑 14 步，发的步数更少也按 14 步计；Enhance Max 按放大后的尺寸计：两边各翻倍、按 32 取整、总像素不超过 3,145,728，例如 832×1216 → 1440×2144，再乘图生图强度）。
- 另加：精准参考每张参考图每张图一份 precise_reference（带精准参考的 V5 Medium 按 High 算）；Vibe 参考（V3 不收）每张图每个超过第 4 个的 Vibe 2 Anlas，每个需要 NovelAI 编码的原图 Vibe 每次调用 2 Anlas（已编码的 Vibe 不收）；HD 每张实际增强的图按增强的 Anlas；放大每次实际完成的放大一份 upscale。
- 账号读不到（转发地址、读取失败）时一律当作不是 Opus：每张图都按 Anlas，宁可多收不少收。
- 合计 × max(分组倍率, 最低分组倍率)（用户分组特殊倍率生效时用它），换算成额度。

**例子（默认价格、分组倍率 1）：**

| 请求 | 扣费 |
|---|---|
| 聊天里发「随机图片」，V5 默认 28 步，Opus 有 V5 额度 | 0.12 元（V5 长步数图 ×1） |
| V4.5 一张 | 0.02 元 |
| V5 1024×1536（超过 1 MP） | 45 Anlas × 0.0225 = 1.0125 元 |
| V4.5 `n=3`（832×1216） | 0.02 + 2 × 20 Anlas × 0.0225 = 0.92 元 |
| V5 832×1216 加 HD（`"hd": true`） | 图片价另加 35 Anlas × 0.0225 = 0.7875 元 |
| V5 1024×1024 28 步，V5 额度已用完（账号有 Anlas） | 30 Anlas × 0.0225 = 0.675 元 |
| V5 832×1216 28 步图生图，强度 0.5，Enhance Max | 按 1440×2144 计 45 Anlas × 0.0225 = 1.0125 元（强度 1 时 89 Anlas，2.0025 元） |

**预扣与结算：** 请求开始前按「最坏情况」预扣：每张图取「按 Anlas」与「同系列最贵的图片价」中较高的一个，加上精准参考、Vibe，要求高清且渠道允许时加每张图的 HD，渠道开了放大时加每张图一次放大；选定 KEY、读到账号后如有需要再补扣。所以**用户余额要够付最坏情况**：例如 V5 1024×1024 实际只收 0.12 元，余额却要有约 0.675 元才能发起；V4.5 一张实收 0.02 元，要有约 0.45 元。请求完成后按实际结算，多扣的退回；失败（含下面的 Anlas 用完报错）全额退回；逐张生成中途停止按已生成的张数收；客户端在 NovelAI 回答后才断开的，按已经做完的调用收；HD 或放大失败、跳过的不收。多 KEY 渠道换 KEY 不重复预扣，按最终出图的 KEY 的账号结算，被拒的 KEY 不收费。

**日志：** 用户的使用日志按项目列出「V5 图片（24 步及以上）×1」「额外图片 ×2」「全价图片 ×1」「高清 ×1」「放大 ×1」「精准参考 ×2」等（不出现 Anlas），以及原有的尺寸、步数、逐张生成说明；日志的价格字段显示这次账单的金额（乘分组倍率之前），不再是模型自己的价格，分组倍率显示实际使用的倍率（已按最低分组倍率抬高）。完整账单（每项的数量、单价、Anlas、分类、账号状态（tier、Anlas、V5 额度：available / used up / unknown）、预扣与实收、所用分组倍率）只给管理员：`other.admin_info.provider_bill`。

**模型广场：** 开启时 `nai-*` 模型显示基础规格内、按模型默认步数一张图的价格（V4.5 等为普通图价，V5 Medium 为 V5 Medium 图价，V5 Full / Curated 为 V5 长步数图价，因为默认 28 步），列出价格表各项，并注明其他尺寸、步数和功能按 NovelAI 价格表计费；按分组的价格表对这些模型用抬高到最低分组倍率后的倍率（`/api/pricing` 的 `novelai_pricing` 带 `min_group_ratio`）。

**自定义模型名：** 渠道用「模型重定向」把别的模型名映射到 NovelAI 模型时，选渠道之前的价格检查不认识这个名字，仍需要给它配一个模型价格（任意值），否则报「价格未配置」；真正扣费时按价格表算。`nai-diffusion-*` 本身不需要配置模型价格。非 NovelAI 渠道（例如转发到另一个 new-api 的 OpenAI 渠道）上的 `nai-*` 模型按请求本身估算，收的就是下面的预扣额（不读账号、不分类，每张图按「按 Anlas」与同系列最贵图片价中较高的一个）。

**账号读取：** 只对 NovelAI 官方地址（`image.novelai.net`）读 `GET /user/subscription`（不花 Anlas，走渠道代理和请求头覆盖），每个 KEY 读到的结果缓存 60 秒（V5 额度剩余 `percent + purchasedPercent` 不到 6% 时只缓存 10 秒，免得额度用完后还按免费价收），读取失败缓存 15 秒（服务器日志「读取 NovelAI 渠道 #N 的 KEY #M 的账户信息失败，图片按 Anlas 计价」）。只在价格表开启、渠道开了下面的开关、或请求只用非 Anlas 额度（见「只用非 Anlas 额度」）时才读。V5 额度可用的判断：`usage.isNegative` 为 false 且 `percent + purchasedPercent ≥ 2`。还读 `usage.timeUntilNextPercent`（每恢复 1% 需要的秒数，0 表示不在恢复；不是数字、负数或超过 30 天时当作没有），只用来估算 V5 额度的恢复时间。读到的结果同时记进渠道（见「渠道列表：V5 非 Anlas 额度、订阅与 Anlas」），只用于显示。

**尚未实测（按对我方更稳妥的一边处理）：** V5 Medium 832×1216 14 步的额外图按公式是 17 Anlas（0.3825 元；不计 Medium 的步数系数是 18），实测见过 15；Enhance Max 按网页端的算法以放大后的尺寸计价（V5 832×1216 28 步、强度 0.5 算出 45 Anlas，与实测一致；以前按原尺寸 ×1.5 计会少收约一半）；基础规格内的图生图、局部重绘在 Opus 上是否真的不花 Anlas（两次实测不花，官方文档写法相反；可用 edits_free_on_opus 改为按 Anlas）；放大超过 1 MP 的图要几 Anlas（按表收 upscale 一份）。

### 渠道列表：V5 非 Anlas 额度、订阅与 Anlas

**显示什么：** 渠道列表「已使用 / 剩余」一栏（表格视图；卡片视图里是余额那一块），NovelAI 渠道在 Anlas 下面多一行：订阅等级（Opus / Scroll / Tablet / Paper；订阅不是有效状态时另有「订阅已失效」）和 V5 非 Anlas 额度「V5：订阅 0% + 购买 101%」（前一个是 `usage.percent`，订阅自带、会慢慢恢复的部分；后一个是 `usage.purchasedPercent`，购买的部分，不会自己恢复）。订阅部分为 0、购买部分还有时，提示框写「订阅部分已用完，V5 图片正在使用购买的额度」，不算用完。用完时显示「V5 额度已用完」和预计恢复时间，不足时显示「V5 额度不足」，Anlas 不够付一张按 Anlas 计价的 V5 基础规格图（30 Anlas）时另有「Anlas 不足」。鼠标移到这一行上看说明：现在 V5 图片花不花 Anlas、预计什么时候恢复（过了估算时间注明「按恢复速度估算」）、Anlas（订阅 · 购买）、到期日、什么时候因为什么读的、上次读取失败的原因。点旁边的 (i) 打开「NovelAI 账号」：每个 KEY 一行（手机上是卡片；订阅失效、用完、不足、读取失败的排在前面；以前读到过、最近一次读取失败的 KEY 也算读取失败，至少和读取失败排在一起，「V5 非 Anlas 额度」一栏同样标「读取失败」），KEY 只显示序号（从 1 开始，和多 KEY 管理一致；服务器日志里的 KEY #M 从 0 开始），KEY 多于 8 个时可以只看需要处理的（订阅失效、用完、不足和读取失败的启用 KEY）。行操作「查询余额」也打开这个对话框。多 KEY 渠道在列表里只显示汇总，例如「V5 额度已用完：2/5 个 KEY」；没有用完、不足或失效的 KEY 时显示有 V5 额度的 Opus KEY 个数（「V5 额度正常：3/5 个 KEY」），不是 Opus 的和读不到额度的另列「不是 Opus：2/5 个 KEY」「V5 额度未知：1/5 个 KEY」（单 KEY 读不到额度时显示「V5 额度未知」）；鼠标移到多 KEY 渠道的汇总上，逐项写几个 KEY 订阅失效、几个用完（和最早的预计恢复时间）、几个不足、几个现在不花 Anlas、几个上次读取失败、尚未读取等。读取账号失败（例如 KEY 已被注销，NovelAI 返回 401）时显示「读取失败」（多 KEY 渠道「读取失败：1/3 个 KEY」），从没读到过的 KEY 不再算作「尚未读取」，以前读到过的 KEY 保留上次的结果并同时标「读取失败」；失败原因按界面语言显示（例如「NovelAI 账户接口返回 HTTP 401：Invalid accessToken.」）。列较窄时（表格视图 1280、1440 像素宽）这些标签在词与词之间换行，不会再把 101% 截成 10%；但这两个宽度下表格比可用宽度宽、要左右滚动，右侧固定的「操作」列在滚动前会盖住这一栏的末尾（1440 时盖住最后一小段，1280 时整栏都看不到），向右滚动就能看全；卡片视图（桌面默认）和 1920 宽时没有这个问题。Anlas 不足的说明写「仅剩 12 Anlas，不够付一张按 Anlas 计价的 V5 图片」，「NovelAI 账号」里另写「基础规格每张 30 Anlas」。

**V5 非 Anlas 额度只管 V5：** 它只用于有效 Opus 订阅在基础规格内（不超过 1 MP、28 步、每次一张）生成的 V5 图片；V4.5 及更早的模型在基础规格内不占用它。用完后 V5 图片要花 Anlas（只用非 Anlas 额度的令牌则被拒绝，见下面「只用非 Anlas 额度」）。订阅失效时所有图片都要花 Anlas。

**怎么判断：** 剩余 = `percent + purchasedPercent`。已用完：`isNegative` 为 true，或剩余不到 2%（和转发判断 V5 是否不花 Anlas 用的是同一条规则：NovelAI 只显示整数，一张图可能用掉剩下的）；不足：剩余不到 10%；NovelAI 拒绝了按读取应在额度内的 V5 图（402）时立即记为已用完，并说明「NovelAI 对读取显示在额度内的 V5 图片要求了 Anlas」。恢复时间按 `timeUntilNextPercent` 估算（和下面「只用非 Anlas 额度」里的恢复时间同一算法：(2 − 剩余) × timeUntilNextPercent 秒；读不到、不在恢复、读取自相矛盾或超过 7 天时写「恢复时间未知」），过了估算时间显示为「V5 额度不足（估算）」，列表里不再显示上次读到的百分比；提示框和详情写「上次读取时：订阅 0% + 购买 0%」和「V5 图片应该已经不花 Anlas；更新余额确认」。用完、不足或订阅失效的 KEY 读取超过 6 小时会标出来（可能已恢复，更新余额确认；横幅里计数，多 KEY 渠道显示这些 KEY 中最早的读取时间）；可用的 KEY 读取再旧也不标；读不到额度的 KEY 不计入横幅，多 KEY 渠道的列表里也不标，只在详情和单 KEY 渠道的列表里标。

**什么时候更新（不额外花 Anlas）：** 请求转发时本来就要读账号（只在官方地址、价格表开启或开了降级开关或令牌只用非 Anlas 额度时），读到的结果每台服务器每个渠道最多每 10 分钟写一次库，KEY 的状态变了立即写，所以 KEY 用完会在出图时自动显示出来；测试渠道、更新余额（单个或全部）也会写。多 KEY 渠道现在可以更新余额：每次最多同时读 2 个 KEY（启用的先读，同一类里最久没读的先读，停用的 KEY 也读），约 30 秒内读不完的保留原来的结果，再点一次读剩下的；同一渠道同时只跑一次更新，另一次直接用它的结果；读取失败的 KEY 另外提示失败的个数，原因在「NovelAI 账号」里（已被注销的 KEY 再点更新也读不出来）。**买完额度后在「NovelAI 账号」里点「更新余额」**：转发会把用完的 KEY 排到最后，可能很久不再读它。想定时更新，在 `deploy/docker-compose.yml` 的 `environment` 里加 `- CHANNEL_UPDATE_FREQUENCY=30`（分钟）后执行 `docker compose up -d`：每 30 分钟更新所有启用渠道的余额，NovelAI 渠道逐个读取启用的 KEY（同一渠道一个接一个、间隔 1 秒，这台服务器上同时最多 4 个），5 分钟内已读过的 KEY 跳过。注意这和渠道页「更新全部余额」按钮是同一个任务：它也会更新其他类型渠道的余额，开了自动禁用的非 NovelAI 渠道余额查到 0 时会被禁用；如果平时点「更新全部余额」没有问题，打开定时也一样。

**横幅和筛选：** 有用完、不足、订阅失效或读取失败的 KEY 时，渠道页表格上方显示「2 个 NovelAI 渠道（3 个 KEY）V5 额度已用完 · 1 个渠道（1 个 KEY）V5 额度不足（低于 10%）· 1 个渠道（1 个 KEY）账号读取失败 · …」，有用完或失效时是红色，并写出最早恢复时间、超过 6 小时未读取的个数（只算启用的渠道和启用的 KEY；一个渠道同时有用完和不足的 KEY 时两段都算它），每 2 分钟、窗口切回来和列表刷新时自动刷新；点「只看这些渠道」只显示这些渠道（不动你选的类型和分组；状态筛选是「已禁用」时改为全部，因为这里只列启用的渠道，否则列表是空的；工具栏的这个筛选也一样），按紧急程度排序（订阅失效、用完、不足、读取失败依次在前，同一类里用完或失效的 KEY 多的、恢复早的、剩余少的在前）：这时排序下拉框显示「V5 紧急程度」，排序方向和拖动排序不可用；在筛选下另选排序（下拉框或表头）就按所选的排，换一个筛选或重新打开筛选又回到紧急程度；关掉筛选后回到原来的排序，在筛选下另选过排序的则保持新选的排序。再点「显示全部渠道」回到原来的列表。工具栏的「V5 非 Anlas 额度」筛选也可以单独选「V5 额度已用完」「V5 额度不足」「订阅已失效」「账号读取失败」（有 NovelAI 渠道时才出现）。多 KEY 渠道只要有一个启用的 KEY 用完就出现在这里（转发会先用其他不花 Anlas 的 KEY）。

**去哪里买：** 用对应 KEY 的 NovelAI 账号登录 NovelAI 官网，在账号的订阅设置里购买，买完回来更新余额；控制台不放链接。这句提示（横幅和「NovelAI 账号」里）只给能看充值信息的人（root 和有「充值与订阅管理」查看权限的管理员），副管理员看得到额度状态但看不到这句提示。

**通知 root：** 某个启用渠道里启用的 KEY 的 V5 非 Anlas 额度变为已用完、或它的订阅变为不是有效状态时，给 root 发一条通知（同一次写入里一起变化的 KEY 合成一条；系统的通知限额按渠道和通知类别分别计算，默认同一类每 10 分钟最多 2 条，见 `NOTIFY_LIMIT_COUNT`、`NOTIFICATION_LIMIT_DURATION_MINUTE`，超出的不补发）：哪个渠道、哪些 KEY（序号）、目前用完几个、预计恢复时间和去哪里买（续订）。同一段用完只发一次；回到可用（剩余 10% 及以上）或账号不再是 Opus 才算这一段结束（订阅失效的一段在订阅恢复有效时结束），之后再次发生、且距这个 KEY 上次同类通知超过 6 小时才再发。发送失败不重发（横幅仍显示，服务器日志写「NovelAI 渠道 #N：通知 … 没有发给任何 root 用户」）。root 要配置能送达的通知方式（个人设置 → 通知）。

**谁能看到：** 和渠道余额一样，有「渠道」查看权限的管理员（含副管理员）；「更新余额」按钮要「渠道」操作权限。普通用户的接口、转发回答、使用日志都不出现这些信息，也不出现 KEY。隐藏敏感信息（眼睛图标）时百分比、Anlas、到期日显示 ••••，状态徽章照常。

**数据：** 每个 KEY 最后一次读取存在渠道的 `other_info.novelai_account` 里（重启后保留，多节点一致；读取失败的原因存英文原文，另存消息键和参数供界面翻译，都不含 KEY），多 KEY 渠道的余额改为启用 KEY 的 Anlas 之和（每个 KEY 的 Anlas 在「NovelAI 账号」里看）。读到的结果和读取失败按读取的时间先后合并，不看写进库的先后：转发读到的结果最多晚 10 分钟才写进库，这期间更新余额读取失败了的，晚到的结果照常显示（比库里的结果新时），但 KEY 仍标「读取失败」，直到之后再读到一次；反过来，比库里的结果更早的读取失败（例如更新余额时某个 KEY 读超时，而这期间转发或测试渠道已写入更新的结果）不会把 KEY 标成读取失败；同一秒内的以后写进库的为准。没有表结构变化。改 KEY、删 KEY 时读取在同一次写入里跟着 KEY 走，余额随后重算；启用 / 禁用某个 KEY 后余额在下一次读取时重算；渠道类型改掉 NovelAI 时清空；编辑渠道时提交的 `other_info` 不能改它。这些记录只用于显示，转发选 KEY 和计费仍按上面「账号读取」的内存缓存。

### 多个账号：Anlas 用完的 KEY 自动换下一个

**是什么：** NovelAI 渠道的某个 KEY 付不起这次请求时，同一个请求原样（尺寸、步数、张数、参考图都不变）改发给这个渠道里其他启用的 KEY，直到有 KEY 出图；渠道里所有 KEY 都不行时，按系统的重试设置换渠道；最后一次尝试仍然没有 KEY 付得起，渠道开了「Anlas 用完时改用不花 Anlas 的出图」才降级；都不行才返回下面的 Anlas 用完提示。始终开启，没有开关；OpenAI 图片接口（生成、图生图、局部重绘）、聊天接口（例如「随机图片」）和原生 `/ai/generate-image`、`/ai/generate-image-stream` 都一样。

**什么算付不起：** NovelAI 返回 402；这个 KEY 10 分钟内被拒过不比这次便宜的请求（直接跳过，不再先被拒一次）；读到的账号余额低于这次请求约需的 Anlas（直接跳过；只在价格表开启或开了降级开关时才读账号）；NovelAI 拒绝过这个 KEY 上按 V5 非 Anlas 额度本应不花 Anlas 的 V5 请求（说明额度实际已用完，即使账号读取还显示有额度），之后 10 分钟内这个 KEY 的 V5 请求按要花 Anlas 判断，在这个 KEY 上出的 V5 图也按 Anlas 计费（账单的账号状态里 V5 额度为 used up）。Opus 本来就不花 Anlas 的请求照常可以发给余额为 0 的 KEY。NovelAI 的其他回答（429「Concurrent generation is locked」、400、500 等）和发出后连接中断都不换 KEY，和以前一样处理。

**怎么换：** 每个 KEY 在一次尝试里最多发一次；先放开付不起的 KEY（它的队列马上轮到下一个请求），再到下一个 KEY 排队，遵守渠道的「单 KEY 排队上限」；其他 KEY 的队列都满时和以前一样返回 429（可换渠道，不会禁用渠道），只有最后一次尝试、渠道开了降级开关、已经试过的 KEY 里有账号能免费出这张图的时，改为在那个 KEY 上降级；每次尝试（每个渠道）排队的总时间不超过 30 分钟，换渠道后重新计；排队时客户端断开就结束，不再占用任何 KEY。被拒的 KEY 不收费；按最终出图的 KEY 和它的账号（Opus、V5 额度、Anlas）结算；预扣只按最坏情况扣一次。一次要多张时，一次调用在同一个 KEY 上生成全部；降级成逐张生成时每张都在同一个 KEY 上，中途被拒按已生成的张数收。转发地址（不是 `image.novelai.net`）的多 KEY 渠道收到 402 也换 KEY：从分配到的 KEY 开始，之后按顺序试其他 KEY；不记 10 分钟标记、不读账号。

**先用不花 Anlas 的 KEY：** 每个请求（只用非 Anlas 额度或允许使用 Anlas 都一样）在渠道里能接它的 KEY（没被判定付不起、队列未满）中，先选这次请求在上面不花 Anlas 的 KEY（按内存里已有的账号读取：有效 Opus、请求在基础规格内，V5 还要求 V5 额度剩余 ≥ 2% 且 10 分钟内没被 NovelAI 拒绝过免费的 V5 图），其次是还没读过账号或读取失败的 KEY，最后才是读到会花 Anlas 的 KEY；选的时候不额外读取账号。同一类里规则不变：单 KEY 排队上限、每个 KEY 同时只生成一个、刚被 NovelAI 拒绝（401、402、403、429）的往后排、最空闲的优先、分配到的 KEY 优先、轮询或随机。所以免费的 KEY 还有排队空位时，请求在它那里排队，不会去花另一个 KEY 的 Anlas；免费 KEY 的队列都满了才轮到其他 KEY。请求本身就要花 Anlas（超过 1 MP、超过 28 步、Enhance Max、不认识的模型）时各 KEY 不分先后。还没读过的 KEY 轮到后先读取账号，读取结果记下后，后面的请求就按它排序。允许使用 Anlas 时，读到这次请求在这个 KEY 上要花 Anlas、而渠道里还有没确认要花 Anlas（没读过账号，或读到免费）且队列未满的 KEY 时，不在这个 KEY 上发：先放开它，到那些 KEY 排队、逐个读取账号，在第一个读到免费的 KEY 上发；之后读到要花 Anlas 或读取失败的 KEY 也放到后面。没有 KEY 能免费出图时（包括读到免费的 KEY 返回 402），才照原样发给放到后面的 KEY，优先第一个放到后面的（通常是分配到的 KEY），每个 KEY 最多发一次；按出图的 KEY 和它的账号结算，读过没发的 KEY 不收费，预扣不变。一次尝试里每个 KEY 最多读一次账号（结果过期后再轮到这个 KEY 也不重读）；排队或读取时客户端断开就结束，不再占用任何 KEY。渠道只有一个 KEY、其他 KEY 都已确认要花 Anlas 或队列都满时，直接在读到的 KEY 上照原样发；请求本身就要花 Anlas 时不这样做。只用非 Anlas 额度的请求不受影响（见「只用非 Anlas 额度」）。账号只在需要时读取（见上一节「账号读取」），价格表、降级开关都关着、令牌也不是只用非 Anlas 额度时通常没有读取结果，各 KEY 不分先后。

**换渠道：** 渠道里没有 KEY 付得起时返回的 503（`service_quota_exhausted`）可以换渠道重试：在「系统设置 → 请求策略 → 会话与重试」的「重试预算」里把「最多重试次数」设为 1 或以上，「自动重试状态码」包含 503（默认 500–503 都重试）。默认最多重试次数为 0，不换渠道。令牌用 `auto` 分组并开了跨分组重试时，重试次数按分组计算（界面提示「不含首次，按分组计算」）：每个分组各试这么多次再换下一个分组。建议把多个账号放进**同一个多 KEY 渠道**（换 KEY 不需要任何设置）；用多个单 KEY 渠道时把它们设成不同优先级：同一优先级内重试是随机选渠道，可能又选到刚用完的渠道（这次尝试不会再发给 NovelAI，直接跳过，但会用掉一次重试）。

**降级只在最后：** 只有系统不会再换渠道（最后一次尝试、503 不在重试状态码里、渠道被固定或会话粘连、客户端已断开等）且这个渠道没有 KEY 付得起时才降级；跨分组重试时，最后一次尝试是后面再没有分组有这个模型的渠道时、所在分组的最后一次尝试。系统用同一个「还剩几次尝试」判断要不要换渠道和要不要降级，两者一致；降级用渠道里账号能免费出这张图的 KEY（有效的 Opus，V5 还要求 V5 额度没用完），优先用最后一个试过的 KEY。还能换渠道时先让其他渠道按原样出图。多个 NovelAI 渠道时建议这个开关都开或都关：最后一次尝试落在没开开关的渠道上就不会降级。

**最后一次尝试：** 渠道里所有 KEY 都是事先已知用完而跳过（这次尝试没有 KEY 返回 402）时，仍会发给其中一个 KEY 一次（照原样，或开关开着时直接按基础规格），由 NovelAI 决定，充值后可以马上恢复。这次尝试里已有 KEY 返回 402、又没有能降级的 KEY 时，直接返回下面的提示，不再到任何 KEY 排队。

**日志：** 用户的日志不出现 KEY 和 Anlas（失败时用户看到的仍是下面的提示）。管理员在 `other.admin_info.conversion_diagnostics` 的 `novelai_key_failover`（只在多 KEY 渠道、有 KEY 被跳过、拒绝或因要花 Anlas 放到后面时写，每次尝试一条，`path` 为「attempt N」，N 是这个请求用过的第几个渠道，跨分组重试时也不重复）里看到这次尝试按顺序用过或跳过的每个 KEY（只写序号）和原因（NovelAI 402 原文、标记到期时间、读到的余额与约需 Anlas、要花 Anlas 放到后面、出图；放到后面的 KEY 最后出图时出现两次）；`multi_key_index` 是最终出图的 KEY。服务器日志里，换下一个 KEY 时打一行「NovelAI 渠道 #N 的 KEY #M 付不起这次请求（…），改用渠道的其他 KEY」，跳过已知用完的 KEY 时打一行「NovelAI 渠道 #N 的 KEY #M 已跳过：…」，读到要花 Anlas、先试其他 KEY 时打一行「NovelAI 渠道 #N 的 KEY #M 上这次请求要花 Anlas，先试渠道里可能不花 Anlas 出图的其他 KEY」（中文需 `DEFAULT_LANGUAGE=zh-CN`）；整个渠道都付不起时仍是下面的「Anlas 不足，这次请求不花 Anlas 无法生成」一行，KEY #M 是请求最后占用的 KEY；剩下的 KEY 都按已知情况跳过、请求最后没有占用 KEY 时不写 KEY 序号，改为「NovelAI 渠道 #N 没有付得起这次请求的 KEY，这次请求不花 Anlas 无法生成：…」；交给其他渠道时末尾写「another channel may serve it」。这些记录只在各节点内存里，重启清空。

### Anlas 用完时改用不花 Anlas 的出图

**是什么：** 渠道开关「Anlas 用完时改用不花 Anlas 的出图」（键名仍是 `novelai_free_fallback`），**默认关**。打开后，知道这个 KEY 的 Anlas 不够付这次请求时（NovelAI 返回 402「Not enough Anlas. Required: X, Available: Y」、这个 KEY 10 分钟内被拒过同样贵的请求、或读到的账号余额低于请求所需），并且渠道里没有其他 KEY 付得起、系统也不会再换渠道时（见上一小节），不再报错，而是在一个账号能免费出图的 KEY 上按 NovelAI Opus 不花 Anlas 的方式出图：每次请求一张、不超过 1024×1024（1,048,576 像素）、不超过 28 步（V5 模型只在 V5 非 Anlas 额度没用完时）。

**位置：** 渠道 → 编辑 NovelAI 渠道 →「请求与响应」→「请求处理」里 NovelAI 的几个开关（「放大（2 倍超分）」下面），下面紧跟「Anlas 用完时返回给用户的错误」输入框。

**怎么降：**

| 请求里 | 改成 |
|---|---|
| 画布超过 1 MP | 按接近原比例缩到约 1 MP，边长为 64 的倍数（1536×1536→1024×1024，1024×1536→832×1216，1920×1088→1344×768）；图生图、局部重绘的原图和蒙版一起缩放 |
| 步数超过 28 | 28 |
| 一次多张（`n`、`n_samples`） | 逐张生成，种子依次为 seed、seed+1…（与 NovelAI 一次出多张时相同），用时约为张数倍；OpenAI 流式请求此时没有预览图 |
| Enhance Max（`upscaled_enhance`） | 关闭 |
| HD、放大 | 跳过（都要花 Anlas），不收费；用户日志写「高清不可用，已按普通尺寸返回」「未放大（不适用）：N 张」（不写原因） |

按实际生成的内容计费：价格表开启时每张图按它的图片价（例如 V4.5 1536×1536 两张降为两次 1024×1024 → 2 × 0.02 元），关闭时按实际生成的张数和尺寸。用户日志多出「尺寸 1536x1536 → 1024x1024、步数 40 → 28、2 张逐张生成」这样的说明（只写改了什么，不写为什么），管理员在这条日志的 `other.admin_info.conversion_diagnostics` 里看到 `novelai_free_fallback`，含 NovelAI 402 的原文和约需的 Anlas，账单明细里 `free_fallback` 为 true。服务器日志有「改按 Opus 基础规格重发」或「直接按 Opus 基础规格发送」一行（中文日志需 `DEFAULT_LANGUAGE=zh-CN`）。

**直接报错的情况（开关开或关都一样）：** 渠道里所有 KEY 都付不起，且没有账号能免费出这张图的 KEY；账号 Anlas 用完，而请求怎么降都要花 Anlas：V5 模型且 V5 非 Anlas 额度已用完、带精准参考、超过 4 个 Vibe 或需要 NovelAI 编码的 Vibe、账号已知不是有效的 Opus（含订阅过期）、模型不认识；请求本来就在基础规格内仍被拒（例如线上出现过的 V5 1024×1024 28 步、额度用完、「Required: 30, Available: 1」）；降下来的请求也被拒或没出图。**不会**把 V5 换成 V4.5，也不会去掉参考图。开关关闭时，渠道里的 KEY 都被 402 拒绝（且不再换渠道）就这样报错，不降级。

**报错内容：** 用户永远看不到 NovelAI 的英文 402。返回 HTTP 503、错误码 `service_quota_exhausted`，提示按用户语言（中文、繁体、英文；用户没设置语言、客户端也不带 `Accept-Language` 时按 `DEFAULT_LANGUAGE`，未设置时为英文，要统一返回中文请设 `DEFAULT_LANGUAGE=zh-CN`，或填写下面的「Anlas 用完时返回给用户的错误」）：

- V5 且额度用完（包括账号读取显示还有额度、但 NovelAI 拒绝了基础规格内的 V5 请求）：「NovelAI 账号的 Anlas 已用完，V5 非 Anlas 额度也已用完，暂时无法生成，请改用 V4.5 或更早的模型，或稍后再试。」
- 其他：「NovelAI 账号的 Anlas 已用完，这次请求需要 Anlas（例如精准参考、多张参考图、超大尺寸），暂时无法生成。」

渠道的「Anlas 用完时返回给用户的错误」（`novelai_no_anlas_message`）填了时原样返回这段文字代替内置提示（开关开关都生效；首尾空白去掉，最多 500 个字，保存时服务端校验）；和其他 new-api 自己的报错一样，结尾会带「(request id: …)」，原生接口按 NovelAI 的 `{"statusCode":503,"message":…}` 格式返回。选 503 的原因：它是 new-api 自己的错误，不计入自动禁用渠道（不会因 Anlas 用完禁用渠道或 KEY），「隐藏上游余额不足报错」也不会改写它；它可以按重试设置换渠道（见上一小节），只有最后一次尝试的这条提示返回给用户。预扣全部退回。NovelAI 的原文、账号和请求的 Anlas 写在服务器日志「NovelAI 渠道 #N 的 KEY #M Anlas 不足，这次请求不花 Anlas 无法生成：…」（请求没有占用 KEY 时为「NovelAI 渠道 #N 没有付得起这次请求的 KEY，…」）和诊断 `novelai_no_anlas` 里（每次尝试一条，第 2 次及以后的 `path` 为「free, attempt N」，N 同样按这个请求用过的渠道计；服务器日志的「格式转换诊断」一行；开启错误日志时也在这条错误日志的 `other.admin_info.conversion_diagnostics` 里），读到账号时还写账号的 V5 额度（`percent`、`purchasedPercent`、`isNegative`）。

**之后的请求：** 一次 402 之后 10 分钟内（或读到的余额不够时），这个 KEY 上不比被拒请求便宜的请求不再先被拒一次：多 KEY 渠道里这个 KEY 直接跳过（见上一小节），其他 KEY 的队列都满时返回 429，不再用这个 KEY；渠道里没有其他 KEY 付得起、也不再换渠道时，开关开着直接按免费方式发送，关着照原样发送一次。更便宜的请求照常先按原样发。直接发送前判断不能降的请求（见上）照原样发一次，由 NovelAI 的回答决定，被拒就报上面的错。这个记录开关开或关都会记。Opus 本来就不花 Anlas 的请求照常可以分到这个 KEY。充值后，账号读取（每个 KEY 最多每 60 秒一次）读到的余额够付被拒的请求时即恢复；单 KEY 渠道在渠道列表更新一次余额也会恢复，按原样发送的付费请求成功一次也会恢复，否则等 10 分钟。只对 NovelAI 官方地址生效，其他转发地址每次都先按原样发送。这些记录只在内存里，重启后清空，多节点各记各的。

**多渠道：** 还能换渠道时不降级，先换渠道按原样出图（见上一小节）；降级成功的请求不会再换渠道。逐张生成期间这个 KEY 一直被占用，排队的请求等得更久。

**限制：** 原生 `/ai/generate-image-stream` 一次要多张时只返回第一张；原图或蒙版用缓存密钥（`image_cache_secret_key`、`mask_cache_secret_key`，例如原生 multipart 请求里作为表单文件上传）时超过 1 MP 的图生图、局部重绘无法缩放，带透明像素的蒙版不缩放，这些请求报上面的错；V5 每张都占用 Opus 的 V5 非 Anlas 额度。

### 只用非 Anlas 额度

**是什么：** 让 NovelAI 请求只用 NovelAI Opus 的非 Anlas 额度出图：永远不花账号的 Anlas，也不按 Anlas 向用户收费。两处设置：

- **全站默认：** 系统设置 → 计费 →「NovelAI 价格」里的「默认只用非 Anlas 额度」（存在 `novelai_pricing` 的 `free_only` 里），**默认关**，升级后行为不变。它和「NovelAI 请求按此表计费」开关互不影响：价格表关着时同样生效，只是按模型价格计费。
- **每个令牌：** 控制台「API 密钥」→ 新建或编辑 →「额度设置」→「NovelAI Anlas」：「跟随站点默认」（默认，已有令牌都是这个）/「只用非 Anlas 额度」/「允许使用 Anlas」。用户可以改自己的令牌；请求参数不能改它。接口字段是令牌的 `novelai_anlas`：空字符串（跟随站点）、`free_only`、`allow_anlas`，其他值返回「Invalid NovelAI Anlas choice」；编辑时不传这个字段则保留原值。

**怎么出图：** 只用非 Anlas 额度的请求在发给 NovelAI 之前就改成基础规格（和上一节「怎么降」同一套规则），从不先按原样发一次：

| 请求里 | 改成 |
|---|---|
| 画布超过 1 MP | 按接近原比例缩到约 1 MP（1536×1536→1024×1024，1024×1536→832×1216，1920×1088→1344×768）；图生图、局部重绘的原图和蒙版一起缩放 |
| 步数超过 28 | 28 |
| 一次多张（`n`、`n_samples`） | 逐张生成，种子依次为 seed、seed+1…；OpenAI 流式请求此时没有预览图；原生 `/ai/generate-image-stream` 只返回第一张，按 1 张预扣和计费（价格表关着时也一样） |
| Enhance Max（`upscaled_enhance`） | 关闭 |
| HD、放大 | 跳过（都要花 Anlas），不收费 |

本来就在基础规格内的请求照原样发。聊天、OpenAI 图片（生成、图生图、局部重绘）和原生接口都一样。

**选哪个 KEY：** 只在账号能免费出这张图的 KEY 上发。已读到账号、确认免费的 KEY（有效 Opus；V5 还要求 V5 额度剩余 ≥ 2%，且 10 分钟内没被拒绝过免费的 V5 图）先用；还没读过账号的 KEY 轮到后先读账号，确认免费才发；读到不是 Opus、V5 额度用完、或账号读取失败的 KEY 跳过。NovelAI 对基础规格返回 402 时，记下这个 KEY（和上面一样 10 分钟），换渠道里的下一个 KEY，再按重试设置换渠道，**绝不改发要花 Anlas 的请求**。逐张生成到一半被 402 拒绝时同样记下这个 KEY，已生成的图保留，剩下的几张（种子不变）换渠道里的下一个 KEY 接着生成；没有 KEY 能接时返回已生成的图、按实际张数计费（使用日志「2 张中生成了 1 张」）。渠道的「Anlas 用完时改用不花 Anlas 的出图」开关对这种请求不起作用。

**计费与预扣：** 每张实际生成的图按它的图片价（普通图 / V5 Medium / V5 / V5 长步数）计费，不会出现按 Anlas 的项目；价格表关着时按模型价格、按实际生成的张数计费。预扣只按基础规格算：每张图按这个模型最贵的图片价（V5 系列默认 0.12 元，其他 0.02 元），不加 HD、放大、精准参考、Vibe，所以余额只要够付这些。分组倍率和最低分组倍率照常。

| 请求（默认价格、分组倍率 1） | 只用非 Anlas 额度 | 允许使用 Anlas |
|---|---|---|
| V5 1024×1024 28 步，Opus 有 V5 额度 | 0.12 元，预扣 0.12 元 | 0.12 元，预扣约 0.675 元 |
| V5 1536×1536 `n=2` | 逐张生成 2 张 1024×1024，0.24 元 | 按 Anlas 计 |
| V4.5 1536×1536 40 步 `n=2` | 2 张 1024×1024 28 步，0.04 元 | 约 2 × 62 Anlas × 0.0225 = 2.79 元 |
| V5，渠道里所有账号的 V5 额度都已用完 | 拒绝，不收费 | 30 Anlas × 0.0225 = 0.675 元（1024×1024） |

**拒绝（不收费，预扣全部退回，不禁用渠道或 KEY）：** 提示按用户语言（中文、繁体、英文），不出现 NovelAI 的英文原文，也不用渠道的「Anlas 用完时返回给用户的错误」：

- 请求本身要花 Anlas：精准参考；超过 4 个 Vibe 或需要 NovelAI 编码的 Vibe；不认识的模型；超过 1 MP、原图或蒙版无法缩放的图生图和局部重绘（原图用缓存密钥、蒙版带透明像素等）；价格表开着且「基础规格内的编辑按图片计费」（`edits_free_on_opus`）关闭时的所有图生图和局部重绘（这时本站按 Anlas 计费；价格表关着时不看这个开关，基础规格内的编辑照常生成）。返回 HTTP 400（`invalid_request`），不换渠道，例如「只用非 Anlas 额度时无法生成，这次请求要花 Anlas：精准参考。可以在令牌设置里允许使用 Anlas。」请求本身无法改写成基础规格（参数不是整数、重复的字段等）时为「只用非 Anlas 额度时无法生成：这次请求无法改成不花 Anlas 的规格。可以在令牌设置里允许使用 Anlas。」
- V5 模型，渠道里每个能出图的账号 V5 额度都已用完：HTTP 503（`service_quota_exhausted`，可按重试设置换渠道），「V5 非 Anlas 额度已用完，约 3 小时后恢复；可以改用 V4.5，或在令牌设置里允许使用 Anlas。」恢复时间按渠道里各账号最近一次读取估算，取最快的一个：(2 − (percent + purchasedPercent)) × timeUntilNextPercent 秒（timeUntilNextPercent 是每恢复 1% 需要的秒数；purchasedPercent 为负时按 0 计）；不到 1 小时显示分钟（向上取整），否则四舍五入到小时；读不到、不在恢复（timeUntilNextPercent 为 0）、读取自相矛盾（`isNegative` 为 true 而 percent 大于 0，即 NovelAI 拒绝了读取显示还有额度的 V5 图）或超过 7 天时不写时间：「V5 非 Anlas 额度已用完，暂时无法生成；可以改用 V4.5，或在令牌设置里允许使用 Anlas。」
- 其他（账号都不是有效 Opus、账号都读取失败、基础规格也被 402 拒绝）：HTTP 503，「这个渠道的 NovelAI 账号现在不能用非 Anlas 额度生成这张图；请稍后再试，或在令牌设置里允许使用 Anlas。」
- 非 NovelAI 类型的渠道（例如转发到另一个 new-api 的 OpenAI 渠道）上的 `nai-diffusion-*` 模型（请求的模型或渠道重定向后的模型）：不发送（这种渠道无法保证不花 Anlas），HTTP 503，可换渠道；最后一次尝试返回「只用非 Anlas 额度时，这个渠道不能生成 NovelAI 图片；请稍后再试，或在令牌设置里允许使用 Anlas。」

**日志：** 用户的使用日志第一行「只用非 Anlas 额度」，接着是改了什么（「尺寸 1536x1536 → 1024x1024」「步数 40 → 28」「2 张逐张生成」「已关闭 Enhance Max」「高清不可用，已按普通尺寸返回」「未放大（不适用）：N 张」，没改就没有）和账单项目（「V5 图片（24 步及以上）×2」等）。管理员：账单明细 `other.admin_info.provider_bill.detail.free_only` 为 true（`free_fallback` 为 false）；`conversion_diagnostics` 里 `novelai_free_only`（改了什么、生成了几张）或拒绝时的 `novelai_free_only_refused`（原因、各 KEY 的账号状态，每次尝试一条），多 KEY 渠道另有 `novelai_key_failover`；账号明细多了 `usage_seconds_per_percent`。服务器日志在拒绝时打「NovelAI 渠道 #N 不花 Anlas 无法生成这次请求（令牌只用非 Anlas 额度）：…」，非 NovelAI 渠道拒绝时打「渠道 #N 不是 NovelAI 渠道，只用非 Anlas 额度的 NovelAI 模型请求不发往这里」（中文需 `DEFAULT_LANGUAGE=zh-CN`）。

**限制：** 转发地址（不是 `image.novelai.net`）读不到账号，直接发基础规格，按图片价计费，无法保证后面的账号是 Opus。账号读取最多缓存 60 秒（V5 额度剩余不到 6% 时 10 秒），这期间 V5 额度刚好用完而账号还有 Anlas 时，NovelAI 可能不返回 402 而直接扣 Anlas（不向用户收 Anlas）。NovelAI 账号接口暂时读不到时，官方地址上的 KEY 都会被跳过，请求被拒绝。原生流式一次多张只返回第一张。`timeUntilNextPercent` 的含义（每恢复 1% 的秒数）来自社区客户端，上线前建议对一个 Opus 账号实际读一次 `GET https://image.novelai.net/user/subscription` 核对；单位不对时恢复时间可能不准或不显示。多节点部署要全部升级后再打开（旧版本节点不认识这个设置，会按允许使用 Anlas 处理）。

### HD（1.5 倍增强）改为按需

渠道开关「NovelAI 高清（1.5 倍增强）」（键名仍是 `novelai_hd_disabled`，默认允许）现在只表示**渠道允许**高清。HD 只用于 OpenAI 格式的图片和聊天接口里 V4 及以上模型的文生图（图片约 1.4 MP 以内），且只有请求要求时才做：`"hd": true`（顶层，或 `extra_fields` / `extra_body` 里），或没写 `hd` 时 `quality` 为 `hd` / `high`；`"hd": false`、其他 `quality`（`standard`、`low`、`medium`、`auto`）或都不写都不做，写了 `hd` 时以它为准（`"hd": true` 配 `quality: "low"` 也做）。HD 要花账号的 Anlas（832×1216 28 步时 V4/V4.5 约 23、V5 约 35），价格表开启时按实际增强的张数向用户收费；KEY 的 Anlas 不够时跳过、不收费，返回普通尺寸。

### 升级说明

- 升级后价格表**默认开启**：NovelAI 渠道和 `nai-diffusion-*` 模型立即按价格表计费，不再用这些模型原来的价格；要先保持原样，到「NovelAI 价格」关掉开关。之前给 `nai-*` 配的模型价格在关闭时仍然生效。
- HD 从「默认做」改为「要求才做」：以前不带 `hd` 的请求都会做 HD，现在不做；需要 HD 的客户端加 `"hd": true` 或 `quality: "hd"`。
- 开关打开时 NovelAI 的 402 不再原样返回，改为上面的 503 提示；开关关闭时也一样。
- Anlas 用完的 KEY 自动换下一个，始终开启：多 KEY 渠道里被 402 拒绝的请求原样改发其他 KEY，以前直接报错。
- Anlas 用完的 503 改为可换渠道重试（受「重试次数」「自动重试状态码」控制；默认重试次数 0 时行为不变）；降级只在最后一次尝试。
- 降级开关关着的渠道也会记录 402（10 分钟），这些 KEY 上的 HD 会跳过，与开关打开时相同。
- 原生接口（`/ai/generate-image`、`/ai/generate-image-stream`）的 `parameters` 里参与计价的字段类型必须正确，否则返回 400「parameters.xxx 的值无效」：`steps` 为整数，`strength`、`inpaintImg2ImgStrength`、`img2img.strength` 为数字（`img2img` 为对象），`upscaled_enhance`、`sm`、`sm_dyn` 为布尔值（`null` 等于不写）。以前 `"steps":"50"` 这样的字符串会按默认值计价。
- 换 KEY 这一项数据库无变化。
- 新增「只用非 Anlas 额度」（见上）：全站默认关（`novelai_pricing` 的 `free_only` 为 false），令牌默认「跟随站点默认」，升级后行为不变。
- 多 KEY 渠道选 KEY 改为先用不花 Anlas 的 KEY（见「先用不花 Anlas 的 KEY」），始终开启：可能让请求在免费 KEY 上多排一会儿队，而不是立刻花另一个 KEY 的 Anlas；允许使用 Anlas 时，读到要花 Anlas 的 KEY 先放开，再读取其他可能免费的 KEY，账号读取次数和排队时间可能略多。
- 账号读取多读 `usage.timeUntilNextPercent`，只用于估算恢复时间。
- 渠道列表显示 V5 非 Anlas 额度、订阅和到期，额度用完 / 不足 / 订阅失效 / 读取失败时有横幅和筛选，用完和订阅失效时通知 root；多 KEY NovelAI 渠道可以更新余额，余额改为各启用 KEY 之和（以前多 KEY 渠道一直是 0 或旧值）。
- `CHANNEL_UPDATE_FREQUENCY` 打开时，定时任务开始读取 NovelAI 多 KEY 渠道的每个启用 KEY（以前跳过）；5 分钟内已读过的 NovelAI KEY 跳过。
- 数据库：只在渠道的 `other_info` 里多一个 `novelai_account`，没有表结构变化；回滚到旧版本时这项被忽略（列表不再显示，多 KEY 渠道余额停在最后一次的值）。
- 数据库：`tokens` 表新增一列 `novelai_anlas`（varchar(16)，非空，默认空字符串 = 跟随站点默认；取值 `free_only`、`allow_anlas`），启动时自动添加，已有令牌为空字符串（SQLite、MySQL 8.0、PostgreSQL 16 上全新安装和从上一版本升级、各启动两次已验证，第二次启动不再改表）；Redis 里的令牌缓存在升级后第一次读取时按数据库重建一次。回滚到旧版本时这一列和 `free_only` 被忽略，只用非 Anlas 额度不再生效（按允许使用 Anlas 处理）。
- 数据库：只新增 `options` 表的一项 `novelai_pricing`（保存过价格表才有）和渠道设置里的 `novelai_no_anlas_message`，没有表结构变化。回滚到旧版本时这两项被忽略，旧版本按模型价格计费（`nai-*` 没配模型价格时会报「价格未配置」，回滚前先配好或在新版本里关掉价格表试运行）、HD 恢复默认做、402 恢复原样返回。

## 二十四、MiniMax 语音合成：OpenAI 音色映射

**是什么：** OpenAI 格式的语音合成（`/v1/audio/speech`）请求里的 `voice` 是 OpenAI 的音色名（`alloy`、`nova` 等），MiniMax 不认识。以前原样填进 `voice_setting.voice_id`，上游报错；不带 `voice` 的请求也报错。现在 MiniMax 渠道（类型 35）先把音色名换成 MiniMax 的音色 ID 再发送。

**怎么换：** `voice` 去掉首尾空白、转成小写后查表（没写 `voice` 时查 `default`）：先查渠道的「OpenAI 音色映射」（键名同样不区分大小写），再查下面的内置表。查到就发表里的音色 ID（去掉首尾空白）；两张表都没有就按请求里写的发送，不转小写（MiniMax 的音色 ID 区分大小写，例如 `English_Graceful_Lady`），所以直接写 MiniMax 音色 ID 的客户端不受影响。请求 `metadata` 里的 `voice_setting.voice_id` 仍然优先。格式、`output_format`、采样率等其他字段不变；计费与音色无关，也不变。

**位置：** 渠道 → 编辑 MiniMax 渠道 →「请求与响应」→「请求处理」→「OpenAI 音色映射」（渠道设置 `minimax_voice_mapping`，JSON 对象：键是客户端发的音色名，值是 MiniMax 音色 ID）。留空只用内置表；这里的条目覆盖或补充内置表，不会让内置条目失效；「填入内置映射」把内置表填进来，方便在它的基础上改。保存时服务端校验：最多 64 条；音色名去掉首尾空白后 1～64 个字，不能有两个只差大小写的名字；音色 ID 去掉首尾空白后 1～256 个字。控制台保存时去掉首尾空白，大小写照原样保存。

**内置表：** 音色 ID 在 MiniMax 国内站（platform.minimaxi.com）和国际站（platform.minimax.io）的系统音色列表里都有，拼写以列表为准。OpenAI 没有公布音色的性别和风格，下表按通常的听感配对。

| OpenAI 音色 | MiniMax 音色 ID | 音色名 |
|---|---|---|
| `alloy` | `Chinese (Mandarin)_News_Anchor` | 新闻女声 |
| `ash` | `Chinese (Mandarin)_Gentle_Youth` | 温润青年 |
| `ballad` | `Chinese (Mandarin)_Lyrical_Voice` | 抒情男声 |
| `coral` | `Chinese (Mandarin)_Warm_Bestie` | 温暖闺蜜 |
| `echo` | `Chinese (Mandarin)_Gentleman` | 温润男声 |
| `fable` | `Chinese (Mandarin)_Radio_Host` | 电台男主播 |
| `nova` | `Chinese (Mandarin)_Crisp_Girl` | 清脆少女 |
| `onyx` | `Chinese (Mandarin)_Reliable_Executive` | 沉稳高管 |
| `sage` | `Chinese (Mandarin)_Wise_Women` | 阅历姐姐 |
| `shimmer` | `Chinese (Mandarin)_Gentle_Senior` | 温柔学姐 |
| `verse` | `Chinese (Mandarin)_Unrestrained_Young_Man` | 不羁青年 |
| `marin` | `Chinese (Mandarin)_Sweet_Lady` | 甜美女声 |
| `cedar` | `Chinese (Mandarin)_Male_Announcer` | 播报男声 |
| 没写 `voice`（`default`） | `Chinese (Mandarin)_News_Anchor` | 新闻女声 |

**升级说明：** 没有数据库结构变化，只在渠道设置里新增 `minimax_voice_mapping`（保存过才有）。回滚到旧版本时它被忽略，OpenAI 音色名又会原样发给 MiniMax。

---

## 二十五、模型真伪审计（默认关闭）

**是什么：** 模型真伪审计第 2 阶段的运维步骤：端到端审计、复核审计、渠道诊断、每周漂移复查、被动统计、透明日志与外部锚定、题库批次的承诺/启用/退役/揭示、评估证据包，以及两道防误判关口（复核前先复检参考、基准启用前的校准验收，见「防误判的两道关口」）。总开关 `fingerprint_setting.enabled` **默认关**，不用这个功能的部署什么都不用做：关闭时不生成任何审计任务，中转路径只多一行只读的被动统计调用，关闭时它也不采样，计费结果逐字段不变。改了哪些文件、合并上游时要保留什么，见第三节表格里「模型真伪审计」那一行。

**快速检测是默认的审计，深度对比可选：** 加进审计的每个站点模型名（`fp_audit_targets` 的一行）默认做免密钥的快速检测（`quick_check`），不需要参考源、官方 Key 或基准，结果按「快速检测」计入用户页的公开状态（见「用户页」「简化设置」）。对比基准的审计叫「深度对比」，按名字可选：列 `enabled` 现在就是「深度对比开启」，`pending_enable` 是「深度对比等基准」；升级前已经开着的名字照旧做深度对比。总开关 `enabled` 管所有定期检测：关着时不安排定期快速检测、不做深度对比；root 手动发起的快速检测仍可用。

**设置和接口：** 控制台「模型审计」页可以改大部分 `fingerprint_setting.*`；其余由 root 或持有「模型审计：操作」的管理员调用 `PUT /api/option/` 修改（请求体 `{"key":"fingerprint_setting.<名字>","value":"<值>"}`），超出范围的值和保留名（见「暂不做的事项与保留名」）会被拒绝。下面的管理接口都在 `/api/fingerprints/admin/` 下，root 和持有「模型审计」权限的管理员能用（管理员默认有，root 可以在用户的权限表里取消，见第二十八节）；用个人访问令牌时需要 `model_audit:read`（查看）或 `model_audit:write`（操作）范围（以前是 `ops:read` / `ops:write`，只带这两个范围的旧令牌要编辑后加上新范围），标了「只认浏览器会话」的接口一律拒绝个人访问令牌（返回 403 `AUTH_SESSION_REQUIRED`），调用方法见下一段。读请求体的接口里写错或多出的字段会被拒绝，不会被悄悄忽略；标了「不需要请求体」的接口不读请求体，发了也被忽略。

**只认浏览器会话的接口怎么调用：** 这 7 个接口（`POST …/log/init`、`POST …/log/keys`、`POST …/evals/import`、`GET` 和 `POST …/batches/<batch_id>/review`、`GET` 和 `POST …/fillers/<语料 id>/review`）都没有控制台页面。控制台的登录状态不是一个能直接带上的 Cookie：页面发请求用的是保存在内存里、约 15 分钟过期的访问令牌，所以不能像其他接口那样用 curl 调用，在地址栏里直接打开也不行。要在**已经用 root（或持有「模型审计」权限的管理员）登录控制台的那个浏览器标签页**里按 F12，打开开发者工具的 Console（Chrome 第一次粘贴时要先按提示输入 `allow pasting`），粘贴下面这个函数并回车：

```js
async function fp(method, path, body) {
  const s = await (await fetch('/api/user/auth/refresh', {method: 'POST'})).json()
  const r = await fetch('/api/fingerprints/admin/' + path, {method, body,
    headers: {Authorization: 'Bearer ' + s.data.access_token, 'Content-Type': 'application/json'}})
  return r.json()
}
```

每次调用它先用登录 Cookie 换一个新的访问令牌（和控制台自己续期走同一个接口，不会退出登录），再调用接口，Console 里显示接口的返回。令牌只在这个函数里用，不会显示，也不要把它复制到别处。在同一个 Console 里这样用：

- `await fp('POST', 'log/init')`（「上线顺序」第 3 步）；
- `await fp('POST', 'log/keys', JSON.stringify({action: 'add_log_key', reason: 'scheduled'}))`（请求体见「密钥轮换」）；
- `await fp('GET', 'batches/<batch_id>/review')`、`await fp('POST', 'batches/<batch_id>/review', JSON.stringify({approve: true}))`（见「LINEUP 会话池」）；
- `await fp('GET', 'fillers/<语料 id>/review')`、`await fp('POST', 'fillers/<语料 id>/review', JSON.stringify({approve: true}))`（见「填充请求」）；
- 导入评估证据包：先执行 `const i = document.createElement('input'); i.type = 'file'; i.click()`，在弹出的窗口里选文件（没弹出时再执行一次 `i.click()`），再执行 `await fp('POST', 'evals/import', i.files[0])`，文件按原样发送。

返回里 `success` 为 false 时看 `message`。函数本身报错（例如 `Cannot read properties of null`）多半是登录已过期：刷新页面、重新登录后再粘贴一次函数。

**当前代码的状态：** 本节写到的接口、系统任务和命令都已实现：第 1 阶段的 15 个管理接口；第 2 阶段新增的 51 个管理接口（透明日志与评估证据包 10 个、被动统计 6 个、端到端与审计账号 6 个、审计目标与运行 22 个、填充语料 6 个、系统概览 `/status` 1 个）和 10 个公开日志接口 `/api/fingerprints/log/*`，对应 61 条访问令牌规则（27 条读、27 条写、7 条只认浏览器会话；读写两类现在要 `model_audit:read` / `model_audit:write`，见第二十八节）；第 1 阶段的 `fingerprint_register` 之外的 10 个系统任务（`fingerprint_e2e_audit`、`fingerprint_confirm`、`fingerprint_channel_diag`、`fingerprint_reference`、`fingerprint_maintenance`、`fingerprint_log_checkpoint`、`fingerprint_log_anchor`、`fingerprint_batch_lifecycle`、`fingerprint_passive`，以及只由接口排队的 `fingerprint_framing`）；`FINGERPRINT_E2E_LAB_ORIGIN` 的启动检查；`new-api fingerprint keygen`；`fpverify` 的 `verify-log`、`verify-entry`、`verify-batch`、`verify-eval` 四个命令。控制台「模型审计」页和用户页「模型状态」后来已经加上（见「简化设置」和「用户页」）。还没有的：「暂不做的事项与保留名」里的功能（只保留设置名），以及数据密钥的重新加密或更换（见「密钥轮换」）。

### 准备（每个实例一次）

1. **数据密钥 `FINGERPRINT_DATA_KEY`**：第 1 阶段已有（第三节表格，`openssl rand -hex 32` 生成）。第 2 阶段又用它加密透明日志的标签密钥、审计账号令牌的副本，以及用 `--seal` 封存的签名密钥。所有主节点相同；保存第一个参考源之前定下来，之后不能改（见下面「密钥轮换」）。另存一份到安全的地方，**和数据库备份分开存放**：备份加上这把密钥就能解开备份里所有加密内容；丢了它，这些内容都无法解密。

   厂商密钥（见「简化设置」）也用它加密保存。**每个应用节点都要用同一个 `FINGERPRINT_DATA_KEY`**（或同一个 `CRYPTO_SECRET`）：多个节点共用一个数据库，数据密钥不同或没设置的节点打不开厂商密钥，用它们的参考源在那个节点上会失败。控制台「厂商密钥」页和「首次设置」页写着是哪个节点回答的（`node`）；某个节点显示「无法读取」（`readable: false`）就是它的数据密钥和保存密钥的节点不一样。

2. **透明日志签名密钥和锚定密钥**：在 `deploy/`（`docker-compose.yml` 所在目录）运行一次（`api.example.com` 换成本站的 API 域名）：

   ```bash
   docker compose run --rm --no-deps --entrypoint /new-api -v "$PWD/fingerprint-keys:/out" new-api fingerprint keygen --origin api.example.com/fingerprint-log --out /out
   ```

   - `--origin` 写成 `<API 域名>/fingerprint-log`：域名全小写、至少含一个点、可以带端口，路径固定是 `/fingerprint-log`。它写进签名密钥的名字，日志初始化之后不能改；换域名等于换一份新日志。
   - 生成四个文件：`log-signing.key`（日志签名私钥，权限 0600）、`log-verifier.vkey`（公开的校验公钥，0644）、`anchor-signing.pem`（锚定私钥，0600）、`anchor-public.pem`（锚定公钥，0644）。命令打印校验公钥、锚定密钥 ID 和要设置的 `_FILE=` 变量（打印的是容器里的 `/out/…` 路径）。目录里已有同名文件时什么都不写，报错退出，不会覆盖。
   - 加 `--seal` 时两个私钥文件用数据密钥加密后再写（内容以 `fpenc:v1:` 开头），`.env` 里要已有 `FINGERPRINT_DATA_KEY`（或 `CRYPTO_SECRET`），否则报「Fingerprint data key is not configured」。这样单独拿到密钥文件没有用，但数据密钥一换，这两个文件也就读不出来了。
   - 然后取消 `docker-compose.yml` 里 `# - ./fingerprint-keys:/run/fingerprint-keys:ro` 那一行的注释（只读挂载），在 `deploy/.env` 里填容器里的路径，再执行 `docker compose up -d`（`docker compose restart` 不会重新读 `.env`，见第二十二节）：

     ```
     FINGERPRINT_LOG_SIGNING_KEY_FILE=/run/fingerprint-keys/log-signing.key
     FINGERPRINT_ANCHOR_KEY_FILE=/run/fingerprint-keys/anchor-signing.pem
     ```

   - 也可以用不带 `_FILE` 的 `FINGERPRINT_LOG_SIGNING_KEY`、`FINGERPRINT_ANCHOR_KEY` 直接放密钥内容，但 compose 只透传 `_FILE` 变量，密钥内容不要写进 `.env`。同一把密钥同时设置两种形式会报错；值为空等于没设置；密钥文件不能超过 16 KiB；文件对同组或其他用户可读时日志里有一行 SysError 提醒，但照常使用。密钥每次用到时才读，不缓存。
   - 服务器只从环境变量或文件读取密钥，密钥不进数据库、不出现在任何接口里。`log-verifier.vkey` 和 `anchor-public.pem` 是公开的，发给要校验日志的人。

3. **密钥保管**：
   - 密钥文件不要放在 `./data`（SQLite 数据库所在目录，备份常常整目录打包），也不要打进镜像。
   - **不要提交进 Git**：仓库的 `.gitignore` 忽略了 `.env` 和 `deploy/fingerprint-keys/`。把密钥生成到别的目录、或复制到仓库里别的位置时 `.gitignore` 管不到，这时不要 `git add -A` / `git add .`，可以在本机的 `.git/info/exclude` 里加上那个目录。
   - 不要和数据库备份放在同一处，也不要放进同一个备份任务；另外离线保存一份。丢了日志签名私钥只能按「泄露」的办法换钥（见下面「密钥轮换」）。
   - 多个主节点用同一套密钥文件。

4. **出站网络**：锚定和端到端审计用固定的出站规则：只用 https 和 443 端口，只连公网地址，直接连接，**不走 `HTTP_PROXY` / `HTTPS_PROXY`，也不认 `TLS_INSECURE_SKIP_VERIFY`**，锚定请求不跟随重定向。服务器要能直接访问：
   - Sigstore Rekor：`rekor.sigstore.dev`（实验实例用 `rekor.sigstage.dev`）；
   - OpenTimestamps 日历：`a.pool.opentimestamps.org`、`a.pool.eternitywall.com`、`ots.btc.catallaxy.com`，以及取升级证明的 `alice.btc.calendar.opentimestamps.org`、`bob.btc.calendar.opentimestamps.org`、`finney.calendar.eternitywall.com`、`btc.calendar.catallaxy.com`；
   - 比特币区块头：`blockstream.info`、`mempool.space`；
   - 本站的公网 API 域名（端到端审计从外面访问自己，见设置 `e2e_base_url`）；
   - 参考源的上游地址（第 1 阶段已有）。
   - 简化设置：OpenRouter 公开模型目录 `openrouter.ai`（读模型列表和价格不带 Key；检查 OpenRouter 厂商密钥也是它），检查官方厂商密钥的 `api.openai.com`、`api.anthropic.com`、`generativelanguage.googleapis.com`（只调用免费的模型列表或密钥信息接口，只看状态码）。和参考源一样直接连接，不走 `HTTP_PROXY`；连不上时控制台改为手动填写模型 ID 和单价，快速检测和审计不受影响。

   这些地址可以用设置 `log_rekor_url`（和对应的 `log_rekor_log_id`）、`log_ots_calendars`、`log_ots_upgrade_hosts`、`log_btc_header_sources` 修改。出站有白名单的，按上面的列表放行。

5. **SQLite**：`SQLITE_PATH` 只写路径（或用默认值）时，会自动加上 `_pragma=busy_timeout(30000)&_pragma=journal_mode(WAL)&_txlock=immediate`；自己写了 `?` 参数时不会再加，参数里要保留 `_txlock=immediate` 和 `_pragma=busy_timeout(30000)`，否则透明日志并发追加时只会报错重试、变慢。

6. **生产不要设置 `DEBUG=true`、`GIN_MODE=debug` 或 `ENABLE_PPROF=true`**：调试输出可能含请求内容和上游错误原文，审计请求里有未揭示的探针文本；`ENABLE_PPROF=true` 还会在 8005 端口开放不需要登录的 pprof。另外，中转请求失败时服务器日志里有一段截短的错误预览；设置了 `ERROR_LOG_ENABLED=true` 时，使用日志里的错误记录还保存上游的错误信息。上游错误回显请求内容时，服务器日志或审计账号那个用户的错误记录里可能有未揭示的探针文本；这对所有用户都一样，不能只为审计账号关掉。是否开启 `ERROR_LOG_ENABLED` 由运维决定，开启时要清楚能查看全部使用日志的管理员都看得到这些记录。

7. **root 的通知方式**：审计的所有通知（38 种，例如锚定超时、审计账号被改动、审计账号余额偏低、基准过期、基准未通过校准验收、渠道诊断不通过）只发给 root 用户，不发给其他管理员。每种通知用自己的通知类型 `fingerprint_<种类>`；同一对象 24 小时内只发一次（基准过期的提醒 7 天一次），而且发出去了才记为已发，没发出去的下次出现时再发。**每个 root 用户都要在「个人设置」→「通知」里把「通知方式」设成能送达的方式**（邮件、Webhook、Bark 或 Gotify）：
   - 没设置过通知方式时默认就是邮件，而安装时自动创建的 root 用户没有邮箱。通知方式是邮件、这个 root 用户却没有邮箱（「通知邮箱」和账号邮箱都为空）时，系统只在日志里写一行 `user <id> has no email, skip sending email`（`DEFAULT_LANGUAGE=zh-CN` 时是「用户 <id> 没有绑定邮箱，未发送邮件通知」），这条通知被当作已发送，24 小时内不再发，实际上谁也没收到。所以什么都不配置的 root 会悄悄丢掉全部审计通知。
   - Webhook、Bark 没填地址，Gotify 没填地址或令牌时也一样：日志里只有一行 `user <id> has no …, skip sending …`（中文日志是「用户 <id> 没有填写 …，未发送 … 通知」），通知被当作已发送。选哪种方式就把它要的地址填全；选邮件还要确认系统设置里的 SMTP 能发信。
   - 同一个用户的同一种通知类型 10 分钟内最多发 2 条（`NOTIFY_LIMIT_COUNT`、`NOTIFICATION_LIMIT_DURATION_MINUTE`），超出的被丢弃、不记为已发，下次出现时再发。

8. **`FINGERPRINT_E2E_LAB_ORIGIN` 只用于实验实例**（见下面「实验实例」），生产不要设置；compose 故意不透传它。

### 设置（`fingerprint_setting.*`）

| 设置 | 默认 | 说明 |
|---|---|---|
| `enabled` | 关 | 总开关，管所有定期检测：打开后定期快速检测（`quick_check_enabled` 默认开）按每日预算运行，深度对比照常运行，每周漂移复查按 `drift_interval_days`（默认 7）自动运行，会花参考源预算 |
| `e2e_base_url` | 空 | 本站公网 API 的 https 源，例如 `https://api.example.com`，不带路径。为空时端到端审计不运行。`ServerAddress` 只作参考 |
| `e2e_allow_private_resolution` | 关 | 打开后这个域名可以解析到内网、回环或 CGNAT 地址（链路本地、未指定和组播地址仍然拒绝），证书照常校验，域名要有有效的公网证书；每条审计记录都公开所用的网络策略 |
| `e2e_client_profiles` | 空 | 端到端请求的客户端请求头配置（JSON）；留空用内置的常见 SDK 请求头。每个配置要给 `openai_chat`、`openai_responses`、`anthropic`、`gemini` 四种协议都配上请求头（各自一组，或用 `*` 一组覆盖没有单独配置的协议），每组都要有 `User-Agent`；缺协议或协议名写错的配置保存时会被拒绝 |
| `e2e_low_balance_quota` | 0 | 端到端审计和复核审计开始时读一次审计账号的余额，低于它就通知 root（`audit_account_low_balance`，每个账号 24 小时一次），审计照常进行；0 为不通知。单位是额度，和用户余额一样，不是美元。余额为 0 或负数时审计不开始（见下面「充值」） |
| `honest_control_runs` | 200 | 登记校准时的诚实模拟审计次数（第 1 阶段已有）。第 2 阶段的方法版本要求它够让「零误判」通过校准验收：`alpha_audit` 为默认的 0.01 时至少 199，否则激活方法版本被拒绝（见「防误判的两道关口」） |
| `audits_per_model_per_day` | 2 | 每个模型每天的端到端审计次数（审计目标可以单独设置）；只在每天审计（间隔为 1）时有效 |
| `audit_interval_days` | 1 | 每几天审计一次（1–30）；审计目标可以单独设置（0 为用这里的值）。1 与以前完全相同，见「每 N 天审计一次」 |
| `budget_unit` | `usd` | 预算上限的单位：`usd` 按美元，`tokens` 按以前的 token 上限。见「预算」 |
| `daily_e2e_usd_budget` / `daily_reference_usd_budget` | 5 / 2 | 每天的美元上限（端到端 / 参考源），按 UTC 日，必须大于 0。预算紧张时先停渠道诊断，再降低端到端审计频率，复核审计永远放行（超额时通知 root） |
| `daily_e2e_token_budget` / `daily_reference_token_budget` | 0 / 0 | `budget_unit` 为 `usd` 时是可选的第二道上限，0 为不限；为 `tokens` 时是唯一的上限，0 按 3,000,000 / 500,000。升级前保存过的值继续生效 |
| `filler_ratio` | 0.25 | 每个探针请求配多少个填充请求（0.25 即每 4 个探针请求配 1 个），0 为不发。升级前保存过的值继续生效：以前默认是 1.0，保存过 1.0 的话填充请求的数量和花费是 0.25 时的 4 倍 |
| `filler_source` | `corpus` | `corpus` 用已启用的填充语料；`none` 不发填充请求，也不发相关通知 |
| `filler_corpus_version` | 空 | 只用这一份语料（`filler-` 加 12 位十六进制）；留空时混用所有已启用的语料 |
| `channel_diag_max_channels` / `channel_diag_daily_per_model` | 5 / 1 | 每次发现问题时诊断的渠道数（0 为关闭）/ 每个模型每天的诊断次数 |
| `batch_activate_after_anchor` | 开 | 题库批次承诺后，等 Rekor 锚定确认了才启用（第一次最多等约一天） |
| `public_log_enabled` | 关 | 和 `enabled` 都打开时，`/api/fingerprints/log/*` 对匿名访问开放；否则只有 root 和持有「模型审计：查看」的管理员（个人访问令牌需 `model_audit:read`）。第 3 阶段之前保持关闭。有启用的 `relay` 审计目标时，公开日志会公开这些名字的判定（概览警告 `relay_targets_in_public_log`），不管用户页显示什么。公开日志写的是每个审计目标的模型键，按站点模型名审计的目标就是站点模型名本身，所以日志里有每个这样的名字和它的判定，包括用户页对用不了它的用户隐藏的名字；有用户可用分组不提供这样的名字时，概览警告 `restricted_names_in_public_log` |
| `public_status_enabled` | 关 | 和 `enabled` 都打开时，登录用户能打开用户页「模型状态」（卡片，`GET /api/fingerprints/models`，只列审计分组是自己可用分组、且这个分组提供的名字），快速检测和深度对比的结果都在上面，见「用户页」；root 始终能读 |
| `passive_sample_rate` | 0.05 | 被动统计的抽样比例；0 为关闭 |
| `passive_confirms_per_day` | 4 | 被动告警每天最多触发的复核审计；0 为只记录 |
| `passive_channel_diagnosis` | 关 | 被动告警是否触发渠道诊断 |
| `passive_hourly_retention_days` / `passive_retention_days` | 14 / 180 | 被动统计按小时的明细保留天数（之后合并为按天）/ 全部保留天数 |
| `quick_check_enabled` | **开** | 控制台叫「自动安排每天的快速检测」。和总开关 `enabled` 都开着时，每天按预算轮换安排参与定期快速检测的名字（站点路径，见「简化设置」里的「任务」）；总开关关着时什么都不安排。以前保存过「关」的保持关（设置只在保存过时才有数据库行）；没保存过的升级后变成开。一个实例第一次安排定期检测时给 root 发一次通知（`quick_daily_started`，带每日上限）。关掉它（或总开关）后，当天还没跑的定期检测到点时取消，不再发请求；取消某个名字的定期快速检测只取消它的轮换检测，欠下的复测照跑 |
| `quick_check_set` | `lite` | 快速检测的探针组：`lite` 或 `standard`（多几个探针，更准一些也更贵）。手动检测时可以另选 |
| `quick_check_daily_usd_budget` | 1 | 预算池 `quick` 每天的美元上限（0–100000，必须大于 0）。不管 `budget_unit` 是什么都按美元算（按次计费的价格换不成 token） |
| `quick_check_daily_token_budget` | 0 | 预算池 `quick` 每天的 token 上限，0 按 300,000。只管价格未知或为 0 的检测（它们的花费记 0 美元，靠这道上限限制；池子的 token 数也只记它们）；有价格的检测只受美元上限限制 |
| `quick_check_max_channels` | 10 | 「逐个渠道检测」时每个名字最多检测几个渠道（1–50） |
| `quick_check_fresh_days` | 14 | 快速检测结果的有效期（3–60 天）：超过这么多天没有新的成功读数，用户页显示「结果已过期」；已复核的不一致例外，一直保留到在不同的两天各通过一次 |
| `quick_check_retention_days` | 90 | 快速检测记录保留天数（7–365）；实际至少保留 `quick_check_fresh_days`+1 天（也至少 8 天），有效期内的记录不会删 |
| ~~`quick_check_public`~~ | — | **已去掉**：快速检测的结果总是按两步规则计入用户页。保存它会被拒绝（「Unknown fingerprint setting」），数据库里留着的旧值被忽略 |

### 上线顺序

**只用快速检测**（不需要参考源、方法版本和透明日志）：

1. 设 `e2e_base_url`（本站公网 API 的 https 源）。
2. 创建默认分组的审计账号并充值（见下一小节）；余额至少留够 3 天的 `quick_check_daily_usd_budget`，否则概览提示 `quick_account_low`。
3. 打开总开关 `enabled`。
4. `quick_check_enabled`（「自动安排每天的快速检测」）默认就是开，按 `quick_check_daily_usd_budget`（默认 1 美元/天）轮换检测。
5. 在「站点模型名」页添加名字（默认开快速检测，不开深度对比）。
6. 要给用户看时打开 `public_status_enabled`。

**开启深度对比时**（每个实例一次，顺序不能变）：

1. **激活第 2 阶段的方法版本**：`POST /api/fingerprints/admin/methods/activate`（不需要请求体）。它按当前设置加上默认的审计参数、被动统计参数和两道防误判关口生成方法定义，一起生效；设置和当前版本相同时只返回当前版本。`honest_control_runs` 太小时会被拒绝（见设置表）。初始化日志之前不写任何日志条目。升级到本版本后要再激活一次方法版本（`POST …/methods/activate`）：新版本带填充规则、评估判据和「每 N 天」的状态窗口规则。激活之前不发填充请求，`audit_interval_days` 也按 1 处理（`/status` 提示 `interval_needs_method`）。
2. **派生空答案记为无效的基准**：`POST /api/fingerprints/admin/baselines/<基准 id>/derive-fc-empty-invalid`（不需要请求体），对第 1 阶段登记、仍在用（active 或 stale）、选项题批次都还是草稿的每个基准各做一次；第 2 阶段之后新登记的基准不需要。它用已有的回答生成一个新基准并重新校准，不调用上游、不花钱；只能在初始化日志之前做；原基准标为 superseded 并保留，旧的选项题草稿批次标为 `discarded`，不删除。新的校准也要通过校准验收，不通过时什么都不派生（见「防误判的两道关口」）。
3. **打开总开关并初始化透明日志**：先把 `fingerprint_setting.enabled` 设为开（没打开时会被拒绝），再在浏览器会话里调用 `POST /api/fingerprints/admin/log/init`（只认浏览器会话，不需要请求体，不可撤销；按上面「只认浏览器会话的接口怎么调用」执行 `await fp('POST', 'log/init')`）。日志签名密钥、锚定密钥和数据密钥都要已经配置好，少一个就拒绝。日志第 0 条记录公钥，随后记录当前方法版本、当时为 active 的基准（包括派生出的 active 基准）所依据的方法版本、这些基准和它们的评估；stale 的基准（包括从 stale 基准派生的）、被替代的基准和用不到的旧方法版本不进日志。审计总是用模型的官方基准，它是 stale 时也一样（即使另有 active 的 OpenRouter 基准）；基准是 stale 的审计在开始时就以 `baseline_stale` 取消、不发请求（运行的 `decision_reason`），公开状态为「证据不足：基准待更新」，这样的模型要重新登记才能审计。没进日志的 stale 基准也不能做漂移复查（手动发起的复查在开始时以 `log_not_ready` 取消）。从这时起检查点（每小时签名）、锚定和题库批次生命周期任务开始运行。
4. **题库批次**：生命周期任务随即承诺批次；启用要等第一次 Rekor 锚定确认（`batch_activate_after_anchor`，最多约一天）。
5. **开始审计**：生产实例创建审计账号并充值、添加审计目标（见下一小节）；实验实例对审计目标运行评估场景：`POST /api/fingerprints/admin/audit-targets/<id>/audit`，请求体 `{"eval":{"scenario":"<场景>","count":<次数>}}`（次数 1–200；场景要在当前方法版本的评估设置里，见「实验实例」）。

### 审计账号与审计目标

- **创建审计账号**：`POST /api/fingerprints/admin/audit-accounts`，请求体 `{"username":"<用户名>","group":"<分组>","token_name":"<令牌名>"}`（可选 `"token_group":"auto"`；每个分组一个有效账号）。它就是一个普通用户加一个普通令牌（令牌不限额度、永不过期），审计请求和真实用户的请求走完全相同的中转和计费路径；只有 `fp_audit_accounts` 表记着它是审计账号，中转代码从不读这张表。分组不存在、本身是 `fp_reference`、或者能用到 `fp_reference` 时会被拒绝。
- **充值**：在「用户」页给这个用户「调整额度」，留出几天的用量。每次端到端审计和复核审计开始时读一次这个用户的余额：为 0 或负数时这次审计在发出任何探针之前取消，并通知 root（`audit_account_unfunded`）；运行以 `cancelled` 结束，`GET /api/fingerprints/admin/runs/<id>` 的 `decision_reason` 是 `audit_account_unfunded`。审计中途余额用完（站点返回 403 余额不足）也一样停止，发同一种通知。`e2e_low_balance_quota` 大于 0 时，余额低于它就提前通知 root（`audit_account_low_balance`，每个账号 24 小时一次），审计照常进行。`GET /api/fingerprints/admin/audit-accounts`（或 `GET …/e2e`）列出每个账号的余额（`quota`）和已用额度。
- **不要手工修改这个用户或它的令牌**：用户的状态、角色、分组、登录凭据，令牌的分组、状态、过期时间、额度上限、模型限制、IP 限制、跨分组重试、自动分组、密钥，任何改动都会被发现，审计以 `audit_account_tampered` 停止并通知 root。要更换就用 `POST …/audit-accounts/<id>/rotate`（请求体 `{"username":"<新用户名>","token_name":"<令牌名>"}`，分组沿用旧账号），停用用 `POST …/retire`，`POST …/check` 立即检查一次（这两个都不需要请求体）。**轮换会新建一个用户**：新用户只有系统给新用户的初始额度，旧用户剩下的余额不会转过去，轮换后先给新用户充值。旧令牌撤销失败时返回 `old_token_revoked: false`，对旧账号再 `check` 一次会重试撤销。创建、轮换、停用都写入操作审计日志。定期自动轮换（`audit_account_rotation_days`）还没有决定，目前按需手动轮换。
- **参考源渠道**：用渠道作参考源时，这些渠道的分组必须恰好是 `fp_reference`，不能再属于任何用户分组，否则审计在发出探针之前停止（`reference_group_leak`）。
- **审计目标是什么**：一行审计目标就表示这个名字在审计里。`quick_check` 是「参与定期快速检测」（新名字默认开），`enabled` 是「深度对比开启」（新名字默认关），`pending_enable` 是「深度对比等基准」。两个都关、又没有正在公开的指控时，用户页不列它（概览提示 `names_not_audited`）；快速检测关着、深度对比只在等基准的名字也一样，基准好之前什么检测都不跑、用户页不列，同样算进 `names_not_audited`。
- **添加审计目标**：`POST /api/fingerprints/admin/audit-targets`，请求体 `{"model_key":"<模型>","public_name":"<对外模型名>","audit_group":"<审计分组>","audits_per_day":<每天次数>}`（`public_name` 留空时用模型名；`audit_group` 留空时是 `default`；`audits_per_day` 为 0 时用设置 `audits_per_model_per_day`；可选 `family`、`audit_protocol`、`enabled`、`quick_check`，以及 `audit_interval_days`（0–30，0 为用设置，见「每 N 天审计一次」））。**默认值变了**：不带 `enabled` 时是 `false`（不开深度对比）、不带 `quick_check` 时是 `true`；以前不带 `enabled` 时默认开深度对比，脚本要开深度对比就显式发送 `"enabled": true`（缺基准时再加 `"enable_when_ready": true`）。开深度对比时这个模型要有 active 或 stale 的基准，审计分组和参考源渠道的分组要通过上面的检查，否则拒绝。`PUT …/audit-targets/<id>` 只改请求体里给出的字段，`DELETE` 在有进行中的运行时拒绝。模型名和已有记录只差大小写、重音或空格时会被拒绝（三种数据库都一样，见下面「只差大小写、重音或空格的模型名」）。
- **按站点模型名审计**：每个对外模型名（如 `[Build]gemini-3.8-flash`）建一个审计目标，`model_key` 和 `public_name` 都填这个名字，`baseline_model_key` 填真实模型的键（如 `gemini-3.8-flash`）。几个名字共用这个键的参考源、基准、KBF/FC 题库、LINEUP 会话池和每周漂移复查，各自有自己的审计、状态、运行、事件、被动统计和渠道诊断。`baseline_model_key` 留空或等于 `model_key` 时用自己的键（保存为空）；启用的目标要求这个键有 active 或 stale 的基准，拒绝时提示里的模型名就是这个键。`relay: true` 标记经过会加入自己提示词的中转渠道的名字：深度对比照常审计、判定和通知 root，但每日 BH 校正把它和其他名字分成两组，用户页从不显示它的深度对比结论；开着快速检测时用户页显示快速检测的结果；没开时显示「中转线路」，除非有效期内还有已判定的快速检测结果（未发现不符、待复核、不一致），那时仍显示它；`PUT` 不带 `relay` 时保持原值。
  - **Gemini 路径**：基准的协议或目标的 `audit_protocol` 是 `gemini` 时，对外模型名只能含字母、数字、`.`、`-`、`_`。带 `[...]` 前缀的名字，启用的目标保存时被拒绝（「Model name {{model}} cannot be audited on the Gemini protocol」），已保存的（例如后来这个键登记了 Gemini 协议的基准）在审计时跳过（跳过原因 `name_invalid_for_protocol`，概览警告 `target_name_invalid_for_protocol`）。同一个键有官方基准时总是用官方基准，所以以后有了 Google 官方 Key，带前缀的名字继续用 OpenRouter 基准的键，官方参考源登记在另一个键下（如 `gemini-3.8-flash-official`，`upstream_model` 填 `gemini-3.8-flash`），给不带前缀的名字用。
  - **建议**：`GET …/target-suggestions?name=<站点模型名>&audit_group=<分组>` 列出这个名字是否在售、能否作为审计目标、审计分组里的渠道和各自 `model_mapping` 映射到的上游模型、分组有没有审计账号、匹配的参考源和基准、已有的审计目标（`legacy: true` 表示按真实模型键建的旧目标）。只给建议，不保存，`baseline_model_key` 要 root 自己确认。
  - **旧目标的转换**：按真实模型键建的旧目标（`model_key` 是真实模型、`public_name` 是对外名字）照常工作。改成按名字审计：`PUT …/audit-targets/<id>`，请求体 `{"model_key":"<public_name>","baseline_model_key":"<原 model_key>"}`；有待运行或运行中的运行时拒绝（「Audit target {{id}} has active runs」），先取消或等它们结束。转换后新键从头开始记录，旧键的状态、运行和事件留在旧键下（`GET …/model-status` 里还能看到，不再刷新）；启用的目标转换时，旧键如有公开状态，和停用、删除目标一样在它最新的状态条目上追加「审计已由运营者停止」的注记。`public_name` 对停用的目标也唯一，所以不能「停用旧的再新建同名的」，只能转换，或先 `DELETE` 旧目标再新建。
  - **共用的题库**：一次端到端审计每层要 2 个可用批次。FC 批次数由登记的 `fc_questions` 决定（每批 `fc_questions_per_batch` 题，默认 16），而 `fc_questions` 默认只够一批，审计会一直因 `bank_low` 被拒；登记时一个名字用 32、两个及以上用 48。预估（`POST …/references/<id>/plan`）返回 `fc_questions_per_batch` 和 `fc_batches_max`（不丢题时能切出的 FC 批次数），小于 2 时不要开始登记。N 个名字共用一个题库，消耗快 N 倍：每个名字每天定期审计 r 次时，一个题库大约能用 (B−1)×20÷(N×r) 到 B×20÷(N×r) 天（B 是 FC 批次数，20 是 `batch_max_uses` 的默认值），有复核审计时更短。
  - **参考源的 `upstream_model`**：可选字段，只改参数档里的上游模型 ID（留空字符串为清除），不用提交整个 `params_profile`；两个一起提交会被拒绝。已经有 active 或 stale 基准的参考源改了它（或 `reasoning`、`params_profile`），审计要重新登记后才用新的参数。
  - **Gemini 默认参数**：新建的 Google 推理参考源默认审计和变体的思考强度都是 `low`（以前是 `minimal`；Gemini 3.x Pro、3.1 Pro、3.7/3.8 Flash 和 Gemini 4 不接受 `minimal`，经本站中转时 2.5 上 `low` 和 `minimal` 一样）。已有的参考源和基准不变。Gemini 2.5 的官方参考源要用显式的 `params_profile`（审计和变体的 effort 留空，输出上限用 Google 推理模型的），因为官方接口原样发送 `thinkingLevel`，而 2.5 只接受思考预算。
  - **用户页**（`GET /api/fingerprints/models`，控制台路径 `/model-status`）：设置 `public_status_enabled`（默认关）和 `enabled` 都打开时，登录用户可以看（个人访问令牌需 `profile:read`）；root 始终能看，副管理员和普通用户看到的一样（按分组过滤，没有任何充值信息）。只列审计分组是用户可用分组、并且这个分组提供该名字的那些名字（审计和抽检只经过审计分组）。每个名字一张卡片：名字、状态和一句说明、最近检测日期；只有深度对比的状态在公开透明日志里有记录时才有「查看状态记录」。不返回渠道、分组、费用、键、批次、基准、模型键、映射到的或检测到的型号，也不公开下次检测时间。`/api/status` 的 `fingerprint_public_status_enabled` 是两个开关都打开的结果。
    - **两种依据合成一个状态**：快速检测和深度对比各出一个状态，已判定的状态（不一致 > 待复核 > 一致）取更差的一方，平手取深度对比；深度对比有一处异常在等确认审计（`review_unconfirmed`）时，快速检测的「一致」不算数。深度对比只在开着时计入，已确认的不一致例外（关掉后仍显示，概览提示 `deep_off_inconsistent`）；中转名字的深度对比从不计入。都没判定时先显示深度对比，再显示快速检测（快速检测的「已过期」「无结论」「不支持」「无法核对」只在名字开着快速检测时显示），否则没开快速检测的中转名字显示「中转线路」，其余显示「尚未检测」。返回的 `basis` 写着用的是哪一种（`deep`、`quick`）。
    - **状态码**：`state` 是 `consistent`、`inconsistent`、`pending_review`、`insufficient`、`not_audited`、`relay`；快速检测的 `reason` 是 `quick_consistent`（未发现不符）、`quick_unconfirmed`（待复核）、`quick_confirmed`（已复核的不一致）、`quick_inconclusive`、`quick_no_reading`、`quick_unsupported`（引擎读不了这个型号，包括引擎没有数据表的厂商的型号，如 `grok-4`、`llama-4-maverick`、`kimi-k2`、`mistral-large`）、`quick_alias`（名字没写明型号，无法核对）、`quick_stale`（结果已过期）；深度对比的原因码不变。`vendor` 按名字自身判断（claude、gpt、gemini、deepseek、qwen、glm、other）。列表按问题优先排序（不一致、待复核、证据不足、一致、过期、尚未检测、无法核对和不支持、中转），同级按名字。
    - **两步规则**：快速检测第一次发现别的模型的迹象只显示「待复核」，计划在之后的某个 UTC 日、至少隔 20 小时再测一次；只有同一目标、同一路径上同样的发现在更早的一天并且至少早 20 小时出现过，才算「不一致（已复核）」。待复核在下一次通过时撤销；已复核的不一致要在不同的两天、相隔至少 20 小时各通过一次才恢复，期间即使超出有效期也一直显示，直到恢复或记录按保留期删除。只有精确型号的发现能指控（见「快速检测」）。
    - **列出规则**：开着快速检测或深度对比的名字都列出；两个都关了但还有正在公开的指控（快速检测待复核或不一致，或深度对比已确认的不一致）时继续列出，标为「已暂停」，欠下的复测照跑（总开关和 `quick_check_enabled` 都开着时）。深度对比确认的不一致只有恢复或删除这个名字才会撤下；快速检测的不一致保留到在不同的两天各通过一次、记录按保留期删除，或删除这个名字；快速检测的待复核在发现超出 `quick_check_fresh_days` 后不再显示（复测没跑时，例如总开关或 `quick_check_enabled` 关着）。
    - **缓存**：每个节点共用一份列表，60 秒内直接用；60 秒到 2 分钟之间先返回旧的，同时在后台重建；超过 2 分钟的（节点闲置了一段时间）不再返回，请求等新的一份；保存或删除名字、批量修改、改了相关设置时换代，下一次请求等新的一份；站点路径快速检测完成时只标记过期，下一次请求先拿到现有的一份（不超过 2 分钟），同时在后台重建（检测可能一两分钟就完成一个，冷生成要读整个保留期的快速检测记录，不让读者每次都等）；生成失败时继续用上一份。生成的语句数和名字数量无关，用户请求只按分组过滤。其他节点的修改、深度对比的判定结果、读数过了有效期这类不换代的变化最多晚 2 分钟。卡片给出最近一次检测的 UTC 日期，所以对用户展示的名字 `audit_interval_days` 最好保持 1（见「每 N 天审计一次」的限制）。
- **批量修改**：`POST /api/fingerprints/admin/audit-targets/bulk-update`（个人访问令牌需 `model_audit:write`），请求体 `{"ids":[…],"quick_check":true|false,"deep":true|false,"relay":true|false}`：`ids` 不能重复，一次 1–1000 个，带 `deep` 时 1–200 个；`quick_check` 和 `deep` 至少给一个，`relay` 只能和 `"deep": true` 一起给，多出的字段被拒绝。`quick_check` 写给每个名字；`"deep": true` 时已开的不动，其余在一次快照上检查：就绪的直接开启，只缺基准的等基准，其他原因列在 `failed`；`relay` 写给开启或等基准的名字；开启或等基准的中转名字（请求里给的或已存的 `relay`）`audits_per_day` 为 0 时设为 1；`"deep": false` 关掉深度对比和等待，原来开着且模型键在日志里有状态的，各追加一条永久的「审计已由运营者停止」注记（失败的模型键列在 `annotation_failed`）。返回 `updated`（行有变化的名字数）、`deep_enabled`、`deep_waiting`、`deep_stopped`、`annotated`。关掉检测不会撤下正在公开的指控（见「列出规则」）。
- **手动触发**：`POST …/audit-targets/<id>/audit`（一次端到端审计，一分钟后开始；可选 `{"window_minutes":<30–1440>}`）、`…/confirm`（复核审计，请求体留空）、`…/channel-diagnosis`（可选 `{"channel_ids":[…]}`）、`POST …/baselines/<id>/drift`（漂移复查，不需要请求体；只能复查 active 或 stale 的基准，其他状态返回「Only an active or stale baseline can be checked for drift」。复查 stale 的基准只是把结果记进透明日志，通过了基准也仍是 stale，不通过也不再发 `baseline_stale` 通知，要重新登记才能恢复审计；每周的自动复查和复核前的复检只查 active 的基准）。总开关关着时这些都会被拒绝（「Model fingerprint audits are disabled」）。`POST …/runs/<id>/cancel`（不需要请求体）取消一次端到端、复核、渠道诊断或漂移复查的运行；已经发出探针的端到端、复核和渠道审计仍记入日志，结果为 INCONCLUSIVE。
- **渠道诊断**会在使用日志里留下 root 的「Model test」消费记录（`other.fingerprint_probe`），不扣费，但计入数据看板（`quota_data`）的排行。
- **LINEUP 会话池**：`POST /api/fingerprints/admin/references/<id>/lineup-pool/plan` 看预估费用（返回里有 `hash`），确认后 `POST …/lineup-pool`，请求体 `{"plan_hash":"<hash>"}`；预估变了会被拒绝并返回新的预估。每个批次装 `lineup_sessions_per_batch` 个会话；回答很长时（例如中文回答接近长度上限），一个批次揭示时的日志条目会超过 1 MiB 的上限，这一组会话就平均分成几个小一些的批次，所以批次数可能比 `lineup_batches` 多（服务器日志里有一行说明）。生成的批次承诺前要人工抽检：`GET /api/fingerprints/admin/batches/<batch_id>/review` 看内容，`POST` 同一路径、请求体 `{"approve":true}` 通过，或 `{"drop":["<会话 id>",…]}` 去掉几条（去掉后批次换一个新 id，要再抽检一次）。这两个接口只认浏览器会话（调用方法见「只认浏览器会话的接口怎么调用」），内容是未揭示的探针，不要截图外传。
- **可选的 token 分帧测量**：`POST /api/fingerprints/admin/references/<id>/framing/plan` 看预估，确认后 `POST …/framing`，请求体 `{"plan_hash":"<hash>"}`；只适用于 OpenAI 参考源，约 0.004 美元；被动统计关着（总开关关或 `passive_sample_rate` 为 0）时会被拒绝。
- 重新登记基准要管理员确认预估费用，系统从不自动花钱；漂移复查不通过时基准标为 `stale` 并通知 root，公开状态为「证据不足：基准待更新」。

### 简化设置：厂商密钥、一键准备基准、快速检测

控制台「模型审计」新增「首次设置」「厂商密钥」「快速检测」三页，「站点模型名」页可以多选添加、一键准备基准。接口都在 `/api/fingerprints/admin/*` 下（root 和持有「模型审计」权限的管理员；个人访问令牌读要 `model_audit:read`、写要 `model_audit:write`）。

- **厂商密钥**（`GET /vendor-keys`，`PUT`/`DELETE /vendor-keys/<source>`，`POST /vendor-keys/<source>/check`；`source` 是 `openrouter`、`openai`、`anthropic`、`google`）：每个来源存一把 Key，用数据密钥加密保存在 `fp_vendor_keys`，任何接口都不返回，只显示最后 4 位；操作审计只记来源（`fingerprint.vendor_key.set` / `.delete`）。没有自己 Key 的直连参考源用它来源的厂商密钥（OpenRouter 参考源用 `openrouter`，官方参考源用对应厂商），参考源列表的 `key_source` 写着 Key 从哪来（`own`、`channel`、`vendor`、`none`）；自己填了 Key 的参考源照旧用自己的。**第一次用一键准备基准之前先填 OpenRouter 的厂商密钥**。「检查」只调用免费的模型列表或密钥信息接口、只看状态码，Key 只放在请求头里。删除厂商密钥不会被拒绝，答复里有多少参考源在用它；那些参考源之后的登记和漂移复查会提示「No API key for …」。所有节点要用同一个数据密钥（见「准备」第 1 条）。
- **多选添加站点模型名**（`GET /site-models?audit_group=<分组>&q=<搜索>`、`POST /audit-targets/bulk`，一次最多 500 个名字）：按真实模型（渠道的模型映射、名字前的 `[...]` 标签去掉后的名字）分组列出分组里在售的名字。添加时每个名字的 `baseline_model_key` 自动填真实模型的键。请求体 `{"names":[…],"audit_group":"<分组>","quick_check":true,"deep":false,"relay":false}`：`quick_check` 不写时为开；`deep`（深度对比）默认关，关着时不做就绪检查、名字只做快速检测，`relay` 照原样保存，先不改审计频率：之后用批量「开深度对比」或单个名字的开关打开深度对比时，审计频率跟随设置（`audits_per_day`=0）的中转名字改为每天 1 次（请求里明确写了 `audits_per_day` 时按请求）。`"deep": true` 时和以前一样：勾了「走中转」（`relay`）的名字每天审计 1 次（`audits_per_day`=1，中转名字的 REJECT 会追加复核审计），之后可以逐个改；基准已就绪的名字直接开启深度对比（总开关开着时当天开始每日审计，在每日审计上限内），还没有基准的名字保存为「等基准」（`pending_enable`）。返回多了 `quick_count`（开了快速检测的名字数），没有等基准的名字时提示「Added {{created}} site names」。基准就绪后在「状态」页点「全部启用」（`POST /audit-targets/enable-ready`），或单个启用；手动关掉深度对比会取消等待。添加审计目标时也可以带 `"enabled": true, "enable_when_ready": true`，只缺基准时同样保存为等基准。
- **一键准备基准**（`POST /quick-setup/propose` 只给方案、不保存；`POST /quick-setup/apply` 创建或复用参考源和判别源，并把名字指向它，这是深度对比的路径：名字按 `"deep": true` 添加，同时开快速检测；`POST /quick-setup/register` 一次确认几个模型的预估费用）：方案里的模型 ID 和单价来自 OpenRouter 公开模型目录（每节点缓存 6 小时；读不到时继续用上次读到的列表，5 分钟后再试；从没读到过时改为手动填写）。有官方厂商密钥时优先用官方来源；名字带 `[...]` 的 Gemini 模型用官方 Google Key 时不能走 Gemini 协议，方案会说明。预算按美元时参考源的单价必须大于 0。确认几个模型时第一个马上开始登记，其余排队（`fp_registration_queue`，`GET /registration-queue` 查看，`DELETE /registration-queue/<id>` 移出）：快速检测任务每 5 分钟看一次，没有登记在跑时开始下一个，开始前重新预估，费用变了就不开始，标为「已放弃」并写明原因（「状态」页提醒重新确认）；排在「开始中」超过 10 分钟的（节点中途停了）重新排队：登记运行和「已开始」在同一个事务里写入，所以重新排队的只会是还没建运行的那条，一次确认不会登记两次。「已放弃」的那条在同一个模型重新开始登记或在「参考源 → 登记队列」里移出后消失。
- **首次设置**（`GET /setup`）：分两条线列出每一步的状态。快速检测（默认）：数据密钥 `data_key`、端到端地址 `e2e_base_url`、审计账号 `audit_account`、给审计账号充值 `fund_account`、总开关 `enable`、每日快速检测 `quick_daily`；深度对比（可选）：厂商密钥 `vendor_keys`、方法版本 `method`、日志密钥 `log_keys`、初始化透明日志 `log_init`（服务器只在审计开启后才初始化透明日志，总开关在第一条线里先开）。`next_step` 是第一条线没做完的第一步，第一条线做完后只有在有名字开着或等着深度对比时（`deep_needed`）才是第二条线的第一步，全部做完时为空；`deep_next_step` 总是第二条线的下一步；`quick_daily_ready` 是总开关和 `quick_check_enabled` 都开着。写着是哪个节点回答的。改设置要等其他节点下次同步（`SYNC_FREQUENCY`，默认一分钟内）。
- **快速检测**（`POST /quick-checks/estimate` 预估，`POST /quick-checks` 按预估确认后开始，`GET /quick-checks`、`/quick-checks/latest`、`/quick-checks/<id>`，`POST /quick-checks/<id>/cancel`）：不需要参考源 Key、不需要基准，十几到几十个请求读出分词器、输出上限、自我介绍等身份信号，判断名字背后像不像它声称的模型。检测方法从开源项目 LLMprobe-engine（AGPL-3.0-only，见 `NOTICE`）移植到 Go 并修改。**它是默认的检测**：站点路径（「经本站」，走审计账号，要 `e2e_base_url` 和有余额的审计账号，按本站价格扣审计账号的钱）成功的读数按「快速检测」计入用户页（见「用户页」）；「逐个渠道检测」直接发给每个渠道（像渠道测试一样记 root 的「Model test」日志，不扣费），只给 root 诊断用，不进用户页。快速检测不写 `fp_runs`、不进透明日志、不触发深度对比的复核或事件；手动检测在总开关关着、日志没初始化时也能用。
  - **读数**（`fp_quick_checks.reading`，只写成功的检测）：`consistent`、`finding`（可以指控的发现，`accuse_key` 是发现的型号或系列）、`inconclusive`、`mapping_differs`（渠道把名字映射到了别的已知型号，通过也不算一致）、`no_reading`、`unsupported`（引擎不认识这个型号）。升级前写的旧行没有读数，读的时候按判定推出，永远不算发现。
  - **本站自己拒绝时不算读数**：站点路径的回答是本站（new-api）在调用任何上游之前自己给的拒绝（`error.type` 为 `new_api_error`）时——状态是 401、402、403、429（审计账号没钱、限流等），或者是 5xx 且错误码为 CPU/内存/磁盘过载保护的 503（`system_cpu_overloaded`、`system_memory_overloaded`、`system_disk_overloaded`）、没有可用渠道的 `model_not_found`、`gen_relay_info_failed` 之一——检测在第一个这样的回答处停下，记为失败（`failed`，错误写明 HTTP 状态和错误码），没有读数，用户页和下一天的花费估算都不看它，平均耗时也不算它；这些请求没有到上游，本站也不对自己回错误的请求扣费，所以记 0 元（本站关于请求本身的 400、413、422 错误照旧是这次探针的观察结果，也记 0 元）。本站自己的其他 5xx 错误可能发生在调用上游之后：请求已经发给上游后连接断开或超时（`do_request_failed`），上游回了 2xx 但本站读不了或转换不了（`bad_response_body`、`bad_response`、`read_response_body_failed`、`empty_response` 等），重试时找不到剩下的渠道（`get_channel_failed`），Anthropic 格式（`/v1/messages`）的本站错误还根本不带错误码；上游可能已经生成（本站还可能按状态重试过），所以这些回答和上游经本站转发的错误一样按下面的最坏情况记账，只算这个探针失败，检测继续。
  - **判定对象**：按名字自身声称的型号判断，不跟渠道映射走。名字没写明型号（如 `best-coder`）时按映射做诊断，用户页永远显示「无法核对」，每日计划不排；名字是引擎没有数据表的厂商的型号（模型广场的按名称识别供应商规则认得出厂商，如 `grok-4`、`llama-4-maverick`、`kimi-k2`、`mistral-large`）时同样只按映射做诊断，但它写明了型号，所以用户页显示「快速检测暂不支持」（`quick_unsupported`），不说名字没写明型号，每日计划按 `not_supported` 不排；名字是引擎认识的精确型号（`gpt-5.5`、规范写法的已测 Claude id、完整的 Gemini id、deepseek/glm/qwen 系列）时，它的发现才能指控；带后缀的名字（`gpt-5.5-vip`、`gpt-5.5-pro`）引擎分不清是营销后缀还是真实变体，按名字自身判断、永远不指控，渠道把它映射到身份不同的已知型号时，通过的读数记为 `mapping_differs`，这类名字的快速检测永远得不出结论，每日计划不排（跳过原因 `mapping_differs`），概览不等检测就提示 `quick_mapping_differs`，要开深度对比才能核实（渠道映射改成同一身份后自动恢复安排）；`claude-opus-4-7-vip` 映射到 `claude-opus-4-7` 这种同一身份的按映射的精确型号判断。
  - **能看出什么**：快速检测看的是分词方式、上游自报的型号等特征，能分辨厂商，部分模型还能分辨代际，**分辨不了同一家里相近的型号**（同一代不同大小，比如 Haiku 冒充 Opus；有的系列连相邻几代也分不出）；Claude 只分新旧两类分词器，GPT 在 lite 探针组上只看上游自报的型号，deepseek/qwen/glm 只到系列。能变成「强」的只有两种读数：GPT 名字的上游自称另一个型号（任何路径）；逐个渠道检测时 Gemini 名字的分词器读出别的系列（站点路径的 Gemini 替换最多是「无结论」）。
  - **花费**：按本站价格估算，记入预算池 `quick`（`quick_check_daily_usd_budget` 美元，不管 `budget_unit`；价格未知或为 0 的检测另受 `quick_check_daily_token_budget` token 限制）：有用量的回答按用量记；没有用量的 2xx、5xx、已发出但没收到回答或被取消的请求，上游可能已经生成，按最坏情况记（按次计价的记一次的价钱）；检测每 5 个请求把已花的钱随心跳写进记录，节点中途停掉或检测出错时，按「已记下的花费」和「预留额」中较大的一个结算。开始前预估变了、价格未知没勾确认、超出今天的余额、同一个名字已在排队，都会被拒绝。一次手动检测实际花费超过预估的 1.5 倍时提前停下。预留：手动检测每个请求按 max(8000, 1.2×上次观察到的中转填充) 个 token 预留填充，定期检测按上次观察到的 1.5 倍（至少 1000；从没观察过时 8000）。用计费表达式定价的模型也能估价：单一固定按次价按次计，其余按 4000 上下文时 100 万输入、100 万输出 token 的价格差计（表达式里额外的固定附加费和请求规则倍率不计入估价）。
  - **通知**：站点路径第一次发现问题时给 root 发 `quick_finding`，确认不一致时发 `quick_confirmed`（每个名字 24 小时一次）；通知只是尽力发送，用户页只看数据行。
- **任务 `fingerprint_quick_check`**：每 5 分钟一次，在运行系统任务的节点上跑：先清理卡住的检测（10 分钟没有心跳的标为失败并结算）和排队的登记，再开始下一个排队的登记，然后（总开关和 `quick_check_enabled` 都开着时）排当天的定期检测、运行到期的检测，最后按保留期删除旧记录（至少 `quick_check_fresh_days`+1 天；排队记录结束 30 天后删除）。两个开关有一个关着、也没有待运行的检测和排队的登记时不创建任务（这个判断缓存 60 秒，控制台的写操作会重置）。
  - **每日计划**（每个 UTC 日一次）：先排欠下的复测（`trigger_kind` 为 `confirm`）：待复核且发现在更早一天的名字（排在当天前两小时内、离发现至少 20 小时）、最新读数是升级前强读数的名字、最新读数已满 40 小时的已复核不一致（这些名字不管有没有参与定期检测都会复测）；再排从未检测过的名字，最后按最久没有成功读数的先排（`daily`，排在 2–20 时）。复测最多花每日上限的一半（没有别的名字等着时可以花全部；排上的第一个复测只要不超过上限就排，比上限一半还贵的复测也不会一直排不上），轮换花到上限的 90% 为止；每个名字按它上次检测的实际花费 ×1.2（没有时按典型花费）计算。每个审计分组同时只跑一个站点路径检测，所以每个分组每天的容量按最近 200 次检测的平均耗时（默认 90 秒）、0.4 的占空比和当天剩余时间算，再减去前几天还没跑完的积压。名字没写明型号（`alias_name`）、引擎不认识的型号（`not_supported`，含引擎没有数据表的厂商的型号）、带后缀又被渠道映射到身份不同型号的名字（`mapping_differs`）、价格未知（`price_unknown`）的名字不排；定期检测要预留的最坏花费（每个请求按上面的填充预留、输出按上限）超过每日上限的名字也不排（`over_daily_cap`，这样的检测每天都会因预算不够被取消；从没观察过填充时按每个请求 8000 token 算，GPT 在 lite 探针组上永远观察不到填充），预估列表里写明原因，要检测就调高每日上限。当天只有复测时也写一条已取消的标记行，同一天不会重排。服务器日志写一行「今天安排了 N / M 个名字（其中复测 K 个），一轮约需 D 天」。「一轮约需几天」（`cycle_days`）按完整一天来算：分组容量按一整天、不按当前剩余时间，今天已经排上或在排队的名字也算在这一轮里，所以不管几点看都是计划器真实的轮换速度。一轮超过有效期时，限制轮换的是每日预算（有轮换名字因为预算排不上）时概览提示 `quick_cycle_too_long`（调高每日预算或把有效期调长），只是分组容量不够（检测耗时太长或积压太多，调高预算也没用）时提示 `quick_cycle_capacity`（把有效期调长）。`POST /quick-checks/estimate` 带 `{"daily": true}` 时用同样的选择，返回 `planned_names`、`recheck_names`（按当天剩余时间算出的今天的计划）、`cycle_days`（按完整一天）和 `over_cap_names`，每项有 `typical_usd`。
  - **领取**：一次任务运行最多 3 个检测并行，领取时跳过本节点正在跑站点路径检测的分组，领到的检测不再等分组锁。
- **新表和新列**：`fp_vendor_keys`、`fp_quick_checks`、`fp_registration_queue`；`fp_audit_targets` 加 `pending_enable`、`quick_check` 两列（可为空）；`fp_quick_checks` 再加 `reading`、`accuse_key` 两列（非空，默认空串）。升级时自动创建，只增不改；`quick_check` 为空的旧目标（这一列出现之前加的）启动时改为开一次，保存过「关」的保持关，重复启动不再改。回滚到旧版本时这些表和列被忽略。
- **删除**：参考源有基准（建设中或在用）或被待运行、运行中的登记用到时不能删，提示写明是哪个基准或运行；审计目标有没结束的运行时不能删，提示写明名字和运行编号。可以改为停用。
- **控制台更快**：概览、审计目标、预算的读取不再随名字数量增加查询次数，每个节点缓存 10 秒（站点模型名 60 秒，快速检测最新结果 5 秒）；同一节点上的修改马上生效，其他节点最多晚 10 秒；接口加 `?fresh=1` 不用缓存。

### 填充请求

- 填充请求是混在每次审计里的普通任务（提问、改写、写邮件、小段代码等），数量是探针请求数 × `filler_ratio`（默认 0.25，即每 4 个探针请求配 1 个），时间在审计窗口里随机，和探针走同一个审计账号、同一种协议、同样的请求头和参数，`max_tokens` 随机取自同一次审计里某个同协议探针请求的值（L0 签名检查用 Responses 协议并带工具，不取它的值；最多 4096）。参考源这部分没排上（LINEUP 和 L0 不发）时，填充请求按剩下的探针请求重新算数量和 `max_tokens`，多预留的条目作废。回答直接丢弃：不计分，不进 results、各层和纯度标记，不计入 `probes_sent`。审计条目另记 `fillers`（实际发出的填充请求数）。填充请求只在预留的预算之内发，超出时这一条记为 `budget_skipped` 跳过，审计照常进行；账号被拒（401、额度用完等）时和探针一样停止审计。
- 只有激活了带填充规则的方法版本才发填充请求（见「上线顺序」）。`filler_source` 为 `none` 时不发，也不发相关通知；`filler_corpus_version` 填一份语料的 id（`filler-` 加 12 位十六进制）时只用这一份，留空时混用所有已启用的语料。
- 填充内容由管理员确认的计划交给参考源生成，加密保存，每条只发一次。仓库里没有任何填充文本，也从不使用用户的对话内容。
- 生成步骤：
  1. `POST /api/fingerprints/admin/references/<id>/filler-pool/plan`，请求体 `{"items":10000,"languages":{"zh":0.6,"en":0.4},"max_usd":5}`。`items` 为 500–50000（默认 10000）；`languages` 是你站上各语言流量的大致占比，每项为 0 或至少 0.05，合计为 1，可选 en、zh、zh-TW、ja、ko、fr、de、es、pt、it、ru、vi、id、th、tr、ar；`max_usd` 默认 `registration_max_usd`。参考源要启用并填了单价。返回预估和 `hash`。
  2. 确认：`POST …/references/<id>/filler-pool`，请求体是第 1 步的请求体再加 `"plan_hash":"<hash>"`（例如 `{"items":10000,"languages":{"zh":0.6,"en":0.4},"max_usd":5,"plan_hash":"<hash>"}`）；预估变了会被拒绝并返回新的预估。以系统任务 `fingerprint_register` 运行（同一时间只跑一个，需要总开关打开），可以用 `POST …/runs/<id>/resume` 续跑；花到 `max_usd` 就停，已生成的部分照常保存。完成后 `GET …/runs/<id>` 的 `progress.filler_result` 列出语料 id、条数、各语言条数和丢弃原因的计数（不含文本）。
  3. 在浏览器会话里 `await fp('GET', 'fillers/<语料 id>/review')`，随机看 30 条和各语言条数（只认浏览器会话，不缓存）。没问题就 `await fp('POST', 'fillers/<语料 id>/review', JSON.stringify({approve: true}))` 启用；`false` 为丢弃，内容随后由维护任务删除。生成成功时，生成用的主题清单就随运行的工作状态一起删除。生成任务还在等待或运行时（例如节点在封存条目之后停了）不能抽检，先续跑到结束。生成失败或被取消、条目还没封存的草稿（`item_count` 为 0）不能抽检和启用，不想续跑就用 `false` 丢弃，丢弃后这个运行不能再续跑。
  4. `GET …/fillers` 列出各份语料（状态、条数、剩余、语言占比、生成用的参考源和运行），不含文本。`POST …/fillers/<语料 id>/retire`（不需要请求体）停用：立即不再取用，等还持有它未发出的填充请求的运行结束后清除内容。用完的语料自动停用并清除。
- 可以用不同的参考源各生成一份，同时启用的几份按剩余条数混着用。生成用便宜的模型就够了。
- 花费：生成记入 `registration` 池（`filler_pool` 行），发送记入端到端池的 `filler` 行。填充请求也会花审计账号在本站的余额，要相应多充值，并调高 `e2e_low_balance_quota`。
- 没有可用语料时审计照常进行、不发填充请求，条目记 `fillers: 0`，运行记录写明原因（`no_active_corpus`、`pinned_corpus_unavailable`、`corpus_exhausted`、`corpus_short`），并通知 root（`fillers_unavailable`，每天最多一次）。剩余不足 500 条或不够 3 天用时通知 `filler_corpus_low`，有待抽检的语料时通知 `filler_review_pending`。系统不会自动补充语料。
- 局限：填充内容由模型生成，强一些的分类器仍可能把它和真人请求分开；而且探针目前不伪装，审计账号本身就能被认出来。填充请求只能让审计流量更像普通流量一些，不能让它看不出来。

### 防误判的两道关口

这两道关口是第 2 阶段后来加上的，用来避免把诚实的渠道判成「不一致」。参数写在方法版本里，不是 `fingerprint_setting.*` 设置，不能在系统设置里放宽或关掉。按上面「上线顺序」第 1 步激活的方法版本已经带上它们；在这之前激活的方法版本没有这两项，行为照旧，要用就再调用一次 `POST /api/fingerprints/admin/methods/activate` 生成新版本。

**复核前先复检参考（`review_recheck`，复用窗口 24 小时）**
- 端到端审计判为 REJECT、要做复核时，如果那次审计用的基准在那次审计开始前 24 小时内既没有登记、也没有通过漂移复查，复核先暂停，系统立即对这个基准排一次漂移复查（已经有排着的漂移复查时就提前用那一次）。同一个基准只排一次，这个模型的几次复核共用。手动发起的复核和被动统计告警触发的复核，只要这个模型还有由 REJECT 开始、尚未结束的复核，也按那次 REJECT 用的基准同样处理。
- 复查通过：复核照常排期。复查不通过：说明参考本身变了（例如官方更新了模型），基准标为 `stale` 并通知 root（`baseline_stale`），复核以 `cancelled` 结束（`progress.recheck.outcome` 为 `baseline_stale`），这次复核不确认、不开事件、模型不会变成「不一致」，公开状态为「证据不足：基准待更新」；之后按上面的说明重新登记基准。复查没有结论、被取消或失败：复核照常执行。
- **最多等 8 小时**（漂移复查 6 小时的发送窗口再加 2 小时）：到时复查还没结束，复核不再等，记为 `timeout` 照常执行。参考源连不上时复查得不出结论，复核也照常执行，所以要保证参考源可用。
- 复查和复核一样不会因为预算被拒绝，花的是参考源预算（`reference` 池）；超出上限时通知 root（`budget_confirm_overdraft`）。暂停的复核不会推迟端到端审计。
- 查看：`GET /api/fingerprints/admin/runs/<复核运行 id>` 的 `progress.recheck` 写着等的是哪个基准（`baseline_id`）、由哪次 REJECT 引起（`run_id`），结束后有 `outcome`（`pass`、`baseline_stale`、`timeout`、`missing`（基准已不在用），或复查本身的结果如 `inconclusive`、`failed`），以及做出结论的那次漂移复查 `drift_run_id`（有的话）。复查是一次漂移复查运行，`trigger_kind` 为 `review_recheck`（已经排着的漂移复查被提前用作复查时也改成这个值），结束之前可以在 `GET …/runs?kind=drift` 里按 `trigger_kind` 和 `baseline_id` 找。

**基准启用前的校准验收（诚实 INCONCLUSIVE 上限 20%）**
- 新登记、重新登记和派生的基准，校准要同时满足三条才会启用：诚实误报率不超过 1.5 × `alpha_audit`（默认 0.015）；这个误报率的 95% 置信上界也不超过 1.5 × `alpha_audit`；诚实模拟审计里 INCONCLUSIVE 的比例不超过 20%。按默认 200 次诚实模拟审计，第二条相当于一次误判都不能有。
- 方法版本里的诚实模拟审计次数（`honest_control_runs`）少到零误判也过不了第二条时，激活方法版本就被拒绝（「Fingerprint threshold calibration.honest_runs is out of range」），免得花完登记费用才发现基准启用不了。
- **不通过时看到的**：登记运行照常结束（`succeeded`），但基准停在 `partial`，运行的 `error` 是「Baseline <id> was not activated: its calibration failed the acceptance (<判据>)」；派生直接返回「Baseline <id> cannot be derived: the new calibration failed the acceptance (<判据>)」，什么都不派生，原基准不变。两种情况都通知 root（`baseline_not_accepted`）。判据形如 `honest_inconclusive=<比例>><上限>`（另两条是 `honest_fpr`、`honest_fpr_upper95`）；`GET /api/fingerprints/admin/baselines/<id>` 的校准报告里 `acceptance.gate` 有同样的数字。原来启用的基准继续使用。
- **怎么办**：`honest_fpr` 或 `honest_fpr_upper95` 不通过，说明这个基准会冤枉诚实的渠道，不要设法启用它，先确认参考源确实是这个模型（上游地址、模型名）。`honest_inconclusive` 不通过，说明诚实模拟审计常常得不出结论，多半是参考源的有效回答太少（经常空答案、报错或超时），先查参考源和超时设置。修好后重新登记（第三节表格里的登记流程：`…/references/<id>/plan` 看预估，确认后 `…/register`），要再花一次登记费用，新基准同样要过验收。派生被拒绝时，原基准仍按旧规则计空答案，和第 2 阶段的方法不兼容，这个模型不会被审计（`method_incompatible`），要审计它只能重新登记；上线顺序的其他步骤照常进行。没有可用基准的模型不审计，`GET …/audit-targets` 的 `skip` 写着原因（例如 `no_baseline`、`method_incompatible`）。

### 预算

- 上限按美元（`budget_unit=usd`，默认）：端到端池 `daily_e2e_usd_budget`（默认 5），参考源池 `daily_reference_usd_budget`（默认 2），预算日按 UTC 日（已定）。token 数照常记录；`daily_*_token_budget` 大于 0 时作为第二道上限，两道都要满足。`budget_unit=tokens` 时只按 token 上限，美元上限不起作用。
- 记的美元金额是这样算的：每个请求的 token 数 × 这次运行所用基准的参考源填写的单价（`price_input_per_m`、`price_output_per_m`）；没有用量、用量为 0 或结果丢失时按最坏情况算。参考源这一侧（LINEUP 参考调用、L0 回放、漂移复查）和登记类运行取这个数和 OpenRouter 报告的费用（自带 Key 时加上游费用）中较大的一个。被审计路径一律按单价算，响应里带的费用字段不用，因为被审计方可以改它；报告的 token 数同样由被审计方填写，超过这个请求的最坏情况（输入按文字长度估算，输出按 `max_tokens`）时按最坏情况记，并标为估算，所以虚报用量耗不光端到端预算。
- 这不是供应商的账单，也不是本站对审计账号的售价。审计账号在本站的花费看它的余额。
- 参考源单价为 0 或参考源已删除时，在美元上限下，端到端审计、渠道诊断和漂移复查开始时以 `reference_unpriced` 取消并通知 root；复核审计照常运行，同样通知。
- 怎么定上限：`GET …/budget` 返回上限的单位（`unit`）和两种上限（`caps`），并对每个启用的审计目标给出每次审计的预计花费（`per_audit` 审计路径、`ref_per_audit` 参考源）、按当前频率每天的审计次数（`audits_per_day`，每 N 天审计时为 1/N）和每天的预计花费（`per_day`、`ref_per_day`）。复核超额的通知写超出的金额，例如 `US$0.42`（按 token 上限超出时写 token 数）。
- 升级前保存过的 `daily_*_token_budget` 继续生效：在美元上限下它成了第二道上限，不想要就设为 0。

### 每 N 天审计一次

- `audit_interval_days` 为 1 时与以前完全相同。为 N（2–30）时，每个审计目标每 N 个 UTC 日为一个周期，每个周期只做一次定期审计。哪一天、几点都是随机的，由数据密钥决定，不能从外部推算；各目标的周期起点也不同。审计目标可以用 `audit_interval_days` 单独设置（0 为用设置的值）。
- 被预算挤掉、开始时被拒或停机错过的那天，在同一周期后面的日子里补上。发出过探针后中止的审计算作这个周期的审计，不补。整个周期都没审计上的不顺延到下个周期，并通知 root（`audit_window_missed`）；因为没有基准、基准过期、方法不兼容或题库不足这类本身有通知的原因错过的周期不另行通知。
- `audits_per_model_per_day` 和审计目标的每天次数只在 N=1 时有效。复核审计、被动告警和手动审计不受影响。
- 「与官方一致」看最近 max(7, 5N+1) 天里至少 3 次通过（N=1 为 7 天）；N≥2 时状态变更条目写明 `window_days`。日常渠道诊断也改为每个周期一次。不一致状态要 3 次通过才解除，N 大时会慢，可以手动审计加快。
- 改 N 会重新划分周期，改的那次可能多一次或少一次审计。
- 限制：某个周期的审计一旦被认出来（探针目前不伪装）或出现在日志里，这个周期剩下的日子就知道不会再有定期审计。观察几个周期后还能推算出周期从哪天开始，周期最后一天如果还没审计就一定会审计。N=1 时同样的事只限于一天之内。知道数据密钥的人能算出全部安排，但这把密钥本来就能解开题库。建议 N 不超过 3。
- N 大时题库批次多半是按 `batch_max_days` 到期退役，而不是用完，`bank_low` 会按到期时间提醒（N=1 时也这样算，所以可能比以前早提醒）。漂移复查的花费可能比审计还多：`drift_interval_days` 可以调大，但不要超过 13（基准 14 天没核对过就过期）。
- 只有激活了新方法版本才生效（见「上线顺序」）。

### 被动统计

- 只有在 `enabled` 打开、`passive_sample_rate` 大于 0、而且有审计目标时才工作；只读、不阻塞请求，计费结果逐字段不变。
- 每个节点在内存里汇总抽样结果，每 60 秒写入数据库一次；重启时最多丢失 60 秒的样本（关机时不补写）。`GET /api/fingerprints/admin/passive/runtime` 只显示处理这次请求的那个节点。
- 检测每小时在主节点上运行一次，而且只在当前方法版本带有被动统计参数时运行；告警最多每天触发 `passive_confirms_per_day` 次复核审计，打开 `passive_channel_diagnosis` 后还会触发渠道诊断。
- **更新到 1.0 后的头 8 天左右，首字时间可能误报。** 1.0 起首字时间从第一段有内容的输出开始算，会比以前长；检测拿最近 24 小时和之前 7 天比，7 天里还是旧算法的数据时，会把它当成「耗时变了」，可能触发复核审计（要花钱）。不想花这笔钱，更新前先把 `passive_confirms_per_day` 设成 0，过 8 天再改回来。

### 锚定

锚定任务每小时运行，最多每 23 小时开始一次新的锚定（一个检查点提交到 Rekor 和至少 3 个 OpenTimestamps 日历），失败的部分在 24 小时内重试。超过 36 小时没有确认的 Rekor 锚定时通知 root（`anchor_overdue`）；接受的日历少于 3 个时通知（`ots_calendars_short`）；OpenTimestamps 证明 48 小时后仍未进入比特币区块时通知一次（`ots_unconfirmed`），14 天后放弃。这些通知多半是出站网络不通（见「准备」第 4 条）。修好之后不用等到下一个整点：`POST /api/fingerprints/admin/log/anchor` 立即排一次锚定任务（`…/log/checkpoint`、`…/batches/lifecycle` 同样立即排检查点和题库批次生命周期任务；不需要请求体；日志初始化之前会被拒绝；同类任务已经在排队或运行时返回那一个，`created` 为 false）。

### 密钥轮换

以下操作都调用 `POST /api/fingerprints/admin/log/keys`（**只认浏览器会话**：按「只认浏览器会话的接口怎么调用」执行，例如 `await fp('POST', 'log/keys', JSON.stringify({action: 'retire_log_key'}))`），每次在日志里追加一条 `keys` 条目。新密钥都用同一个 `--origin` 生成到新的子目录（`keygen` 每次都生成日志和锚定两把密钥，只用需要的那个文件），例如：

```bash
docker compose run --rm --no-deps --entrypoint /new-api -v "$PWD/fingerprint-keys:/out" new-api fingerprint keygen --origin api.example.com/fingerprint-log --out /out/2027-01
```

**日志签名密钥，按计划轮换：**
1. 在 `.env` 里把 `FINGERPRINT_LOG_SIGNING_KEY_FILE` 改成新文件（`/run/fingerprint-keys/2027-01/log-signing.key`），把旧文件填进 `FINGERPRINT_LOG_PREVIOUS_SIGNING_KEY_FILE`（`/run/fingerprint-keys/log-signing.key`），所有主节点 `docker compose up -d`。
2. 立即调用，请求体 `{"action":"add_log_key","reason":"scheduled"}`：日志同时列出新旧两把公钥，下一个检查点由两把密钥共同签名。
3. 等下一个检查点签好（每小时一次）后调用 `{"action":"retire_log_key"}`：日志只列新公钥。在已保存的、覆盖这次轮换的检查点带上旧密钥的签名之前，这一步会被拒绝，过一小时再试。
4. 删掉 `.env` 里的 `FINGERPRINT_LOG_PREVIOUS_SIGNING_KEY_FILE`，`docker compose up -d`；公布新的 `log-verifier.vkey`。旧的私钥文件按上面「密钥保管」的要求销毁或离线保存。

**日志签名密钥泄露或丢失：** 只配置新密钥（不填 PREVIOUS），调用 `{"action":"add_log_key","reason":"compromise"}`：日志只列新公钥，不需要旧密钥。用 `fpverify` 校验的人要用 `--vkey` 改为固定新公钥，并公开说明原因。

**锚定密钥：** 把 `FINGERPRINT_ANCHOR_KEY_FILE` 改成新的 `anchor-signing.pem`，`docker compose up -d`，然后调用 `{"action":"set_anchor_key"}`：日志只列新的锚定公钥，不保留重叠期。改了文件、还没调用这一步之前，Rekor 锚定会跳过并通知 root（`anchor_key_missing`）；OpenTimestamps 照常进行。

**数据密钥不能原地更换**：没有重新加密的功能。换了它：已保存的参考源 Key 要重新填写；审计账号要轮换（令牌副本读不出来）；未揭示的题库批次读不出来，只能丢弃；用 `--seal` 封存的密钥文件读不出来；透明日志的标签密钥也读不出来，之后的渠道诊断在写日志之前就失败、不留记录。实际上相当于用新的 origin 和新密钥重开一份日志，目前没有现成步骤；只在数据密钥泄露时才值得这样做。

### 只差大小写、重音或空格的模型名（MySQL 的排序规则）

MySQL 默认的排序规则比较字符串时不区分大小写、重音和末尾空格，第 1 阶段按模型名（`model_key`）建索引的表在 MySQL 上会让这类模型名共用一行。程序按模型名读取时在 Go 里精确比较，不会把另一个模型的记录当成自己的。为了不让这类模型名在 MySQL 上混在一起，审计目标在三种数据库上都按同样的规则检查（有意保持一致，SQLite 和 PostgreSQL 上也会拒绝）：

- 添加审计目标时，模型名和已有的状态、参考源或基准记录只差大小写、重音或空格（例如 `Model-A` 和 `model-a`），会被拒绝：「Model {{model}} differs only in case, accents or spacing from the fingerprinted model {{other}}」。
- 两个审计目标的模型名或对外名只差这些时，后添加的那个也会被拒绝（「An audit target already exists for model …」或「An audit target already uses the public name …」）。

只在 MySQL 上有的影响（SQLite 和 PostgreSQL 没有）：

- 同一来源下已经有这样一个模型名的参考源时，再保存另一个写法会被拒绝（「A reference for model … from source … already exists」，提示里是已保存的那个写法）。
- 被动统计里这类模型名合并成一行计数。

要审计这类模型，请在渠道和模型配置里统一模型名的写法；换一种数据库也不能让它们成为两个审计目标。

### 检查与校验

- `GET /api/fingerprints/admin/status` 汇总状态（方法版本、日志、端到端目标、审计目标、当天预算、进行中的运行、基准数），`warnings` 是待处理事项的英文代码：
  - 下面标了「深度对比」的警告只在有名字开着或等着深度对比时出现；
  - `method_without_audit_suite`（深度对比）：没有启用的方法版本，或当前方法版本没有审计参数（见「上线顺序」第 1 步）；
  - `log_not_initialized`（深度对比）：透明日志还没初始化；
  - `e2e_base_url_missing`：有名字开着快速检测或深度对比，而 `e2e_base_url` 没设或不合法（设置了 `FINGERPRINT_E2E_LAB_ORIGIN` 的实验实例不报）；
  - `no_audit_account`：有开着检测的名字在它的审计分组里没有可用的审计账号；
  - `baseline_stale`（深度对比）：有基准标为 `stale`，要重新登记；
  - `fillers_not_configured`（深度对比）：`filler_source` 为 `none`，或没有还有剩余的启用语料（见「填充请求」）；`filler_items_left` 是剩余条数；
  - `anchor_overdue`（深度对比）：超过 36 小时没有确认的 Rekor 锚定（还没有锚定时从日志初始化算起），见「锚定」；
  - `lineup_review_pending`（深度对比）：有 LINEUP 批次等人工抽检；
  - `root_notice_unreachable`：没有启用的 root 用户，或某个启用的 root 用户的通知方式发不出去（通知方式是邮件时还要系统设置里配好 SMTP），见「准备」第 7 条；
  - `reference_unpriced`（深度对比）：`budget_unit` 为 `usd`，而某个启用的审计目标所用基准的参考源单价为 0 或已删除，见「预算」；
  - `interval_needs_method`（深度对比）：设置了 N≥2（`audit_interval_days` 或审计目标自己的），但当前方法版本没有间隔规则，仍按每天审计，见「上线顺序」第 1 步；
  - `quick_daily_off_master`：有名字等着快速检测，但总开关没开；
  - `quick_daily_off_quick`：总开关开着，但「自动安排每天的快速检测」（`quick_check_enabled`）关着；
  - `quick_cycle_too_long`：按每日计划的选法（每日上限、分组容量、跳过原因，按完整一天算），一轮快速检测比结果有效期长，或者一天的预算一个轮换名字都排不上（这时控制台写「一个也排不进一天」，不写天数），而且是每日预算把轮换名字挡在外面，用户页会出现「结果已过期」；
  - `quick_cycle_capacity`：一轮快速检测比结果有效期长，但每日预算够用，限制它的是审计分组一天能跑的检测数（按平均耗时和积压算），调高预算没用，请把结果有效期调长；
  - `quick_account_low`：默认分组审计账号的余额不够 3 天的 `quick_check_daily_usd_budget`；
  - `quick_price_unknown`：有参与快速检测的名字价格未知，不会安排定期检测（在模型价格里给它设价格）；
  - `quick_mapping_differs`：有名字最近 7 天的站点读数是 `mapping_differs`，或参与定期检测的带后缀名字被渠道映射到身份不同的型号（每日计划不排它，不计入「最近 7 天检测过 X / Y」的 Y）（检查渠道的模型映射，或给它开深度对比）；
  - `names_not_audited`：有名字没有在跑任何检测（快速检测关着，深度对比关着或只在等基准），用户看不到它（检测都关了、但还有未解除的指控而继续显示在用户页上的「已暂停」名字不算，`targets.unaudited` 同样不算）；
  - `deep_off_inconsistent`：有名字的深度对比已关，但仍显示深度对比确认的不一致（重新开启深度对比才能恢复）。
- `GET …/status` 还给出 `targets.total`、`quick_on`、`deep_waiting`、`unaudited`，用户页的 `public_counts`（按状态）和 `public_basis`（按依据），以及 `quick_coverage`：参与快速检测且能检测的名字（`eligible`）、不支持的（`unsupported`，含引擎没有数据表的厂商的型号）、名字没写明型号的（`alias`）、从未检测（`never_checked`）、已过期（`stale`）、这些能检测的名字里近 7 天检测过的名字和次数（`checked_7d`、`checks_7d`，所以 `checked_7d` 不会超过 `eligible`）、今天安排的检测（`planned_today`）、按每日预算和分组容量一轮要几天（`cycle_days`，和每日计划同一套选法、按完整一天算出，今天已经排上的名字也算在内，不随查看的时间变化；总开关或每日快速检测关着、没有审计账号、一天的计划一个轮换名字都排不上时为 0，控制台不显示「每个名字大约每 N 天检测一次」）。`GET …/audit-targets` 每行有 `vendor`、`quick`（最新成功读数、更新的失败尝试、下次检测时间、是否在跑、能否检测、名字是否没写明型号）、`public`（和用户看到的一样，没列出时为空）和 `deep_status`。
- 运行：`GET /api/fingerprints/admin/runs`（`?kind=` 只看一类，例如 `e2e`、`confirm`、`channel`、`drift`、`baseline`）和 `GET …/runs/<id>`。`trigger_kind` 说明运行是怎么来的（`scheduled` 按计划、`manual` 手动、`reject` 由 REJECT 引起的复核、`passive` 被动告警、`review_recheck` 复核前的复检等），`trigger_ref` 是引起它的对象（例如 `fp_runs:<运行 id>`），复核的 `confirm_of` 是它复核的那次运行；`decision_reason` 说明它为什么这样结束，开始时就取消的运行在这里写着原因（例如 `audit_account_unfunded`、`baseline_stale`、`log_not_ready`、`bank_low`、`budget`、`reference_unpriced`、`fillers_unavailable`）；`error` 是英文的错误文字（服务器日志里也是这段），登记、LINEUP 会话池和 token 分帧运行失败时，`progress.error_message` 是同一个错误的消息键和参数（`{"key":…,"params":…}`），供控制台翻译，续跑时清空。登记和 LINEUP 会话池运行的请求里有未揭示的探针文本，参考源拒绝请求或一直出错时，`error`、`progress.error_message` 和服务器日志只记 HTTP 状态和错误码（没有错误码时记错误类型），不记参考源的错误文字，因为它可能回显请求内容；要看原文请到参考源自己的控制台或日志里查。
- 其他查看接口：`GET …/model-status`（每个模型在各条路径上的状态和原因）、`GET …/incidents`（事件列表，`?model_key=` 只看一个模型）和 `GET …/incidents/<id>`（一个事件和它的处理记录）、`GET …/audit-targets/<id>/channels`（这个模型每个渠道最近一次诊断的结果）、`GET …/passive/summary`（被动统计各节点按小时数据的汇总，`?model_key=`、`?channel_id=` 只看一个模型或渠道）、`GET …/passive/alarms`（被动告警列表，可用 `?model_key=`、`?detector=` 过滤）、`GET …/references/<id>/framing`（OpenAI 参考源的 token 分帧测量结果）、`GET …/log/status`（日志、最新检查点、公钥、各类锚定的状态和最近的相关通知）、`GET …/runs/<id>/requests`（一次运行每个请求的时间、状态和扣费，不含探针和回答）、`GET …/budget`（最近 7 天每个预算池的用量、当前上限及其单位，以及每个审计目标的预计花费（见「预算」），`?days=` 可取 1–60，含当天；登记、LINEUP 会话池和 token 分帧运行在结束后才记入 `registration` 池，记在运行第一次开始的那天，失败后续跑的运行再次结束时补记续跑后的花费）。
- 处理事件：`POST …/incidents/<id>/actions` 记录处理动作，请求体 `{"action":"<动作>","note":"<说明>"}`，动作是 `channel_disabled`（停用了渠道）、`channel_removed`（删除了渠道）、`route_changed`（改了路由）、`upstream_contacted`（联系了上游）或 `other`，`note` 必填；`POST …/incidents/<id>/resolve` 标为已处理，请求体 `{"note":"<说明>"}`（`note` 可以省略）。`POST …/log/annotations` 给一条日志条目追加注释，请求体 `{"target_log_index":<条目序号>,"note":"<说明>"}`，两项都必填。这些说明都写进透明日志、**会公开**，写进去就删不掉：只能是 1–500 个字符的纯文本，不能含 `://`，也不能含任何渠道的名称或渠道地址里的域名（4 个字符以上，不分大小写），否则被拒绝。
- `POST …/batches/<batch_id>/discard`（不需要请求体）丢弃一个草稿题库批次；只对草稿有效（草稿从未公开，不写日志），其他状态返回「Probe batch … is not a draft」。
- 校验透明日志：在仓库目录编译 `fpverify`，用 root 或持有「模型审计：查看」的管理员的个人访问令牌（范围 `model_audit:read`，以前的 `ops:read` 不再有效；打开 `public_log_enabled` 之后不需要令牌）：

  ```bash
  go build -o fpverify ./cmd/fpverify
  read -rs FP_TOKEN && export FP_TOKEN
  ./fpverify verify-log --base-url https://api.example.com --vkey "$(cat deploy/fingerprint-keys/log-verifier.vkey)" --bearer-env FP_TOKEN
  ```

  退出码 0 为通过、1 为校验失败、2 为参数错误、3 为不完整。`--full` 检查每一条，`--state <文件>` 指定信任状态文件（默认 `$XDG_CONFIG_HOME/fpverify/<origin>.json`，没设 `XDG_CONFIG_HOME` 时是 `~/.config/fpverify/<origin>.json`；每次校验通过后都会更新，下次从这里接着校验），`--anchors new|all|none` 选择检查哪些锚定（默认只查新的），`--require-anchors` 让某个 UTC 日没有校验过的锚定时判为失败。其他三个命令用同样的 `--base-url`、`--vkey`、`--state`、`--bearer-env` 参数：
  - `verify-entry <序号>` 校验一条日志条目和它在最新检查点里的包含证明，加 `--deep` 还会取回并校验它引用的每一条；
  - `verify-batch <批次 id>` 按承诺校验一个已揭示的题库批次，`--check-usage` 同时检查用过这个批次的审计，`--out <文件>` 把揭示的内容写到文件；
  - `verify-eval <序号> --bundle <文件>` 用条目指明的评估证据包文件（「实验实例」里导出、导入的那个文件）校验一条端到端评估条目，`--all` 同时校验这个证据包记入日志的其他条目。

### 实验实例（验收用）

- 单独的实例、数据库和密钥，origin 用自己的（例如 `lab.example.com/fingerprint-log`），自己初始化日志。实验密钥绝不签生产检查点，生产密钥也不要拿到实验实例上。
- 设置 `log_rekor_url=https://rekor.sigstage.dev`、`log_rekor_log_id=d32f30a3c32d639c2b762205a21c7bb07788e68283a4ae6f42118723a1bea496`（Rekor staging）；`public_log_enabled` 始终关闭，实验日志不公开。出站白名单里用 `rekor.sigstage.dev` 代替 `rekor.sigstore.dev`。
- `FINGERPRINT_E2E_LAB_ORIGIN`：被审计的实验源站（http 或 https 源，可以带端口，不带路径；IP 地址不能是链路本地、未指定或组播地址）。compose 不透传它，要在实验实例自己的 `environment` 里加。值不合法时启动日志里有一行 SysError，这个变量被忽略。设置了它的实例不做每日审计计划、复核审计和渠道诊断，审计类的运行只有评估场景和每周漂移复查（漂移复查照常花参考源预算）；检查点、锚定和题库批次生命周期照常运行。被动统计不会自动关闭：实验实例要把 `fingerprint_setting.passive_sample_rate` 设为 0，否则评估流量会被抽样，被动告警还会刷新实验实例的模型状态（告警要触发的复核审计在实验实例上被拒绝，记为 `enqueue_failed`）。
- 评估证据包：`GET /api/fingerprints/admin/evals/bundle?model=<模型>&method_version=<版本>` 导出（可选 `&checkpoint_size=<检查点大小>` 指定按哪个已保存的检查点出证明，默认最新的；文件名 `fp-eval-bundle-<哈希前 12 位>.json`，响应头 `X-Fingerprint-Bundle-Sha256` 是完整哈希），在另一个实例上 `POST /api/fingerprints/admin/evals/import` 导入（只认浏览器会话，按「只认浏览器会话的接口怎么调用」里导入证据包的那一条执行）：请求体就是导出的文件，原样发送，不超过 16 MiB；重新排版或改动过的文件会被拒绝；导入的实例要先初始化日志。服务器只保存证据包的哈希，**每个导出、导入过的文件都要自己存档**。生产实例只在某个方法版本需要引用评估结果时才导入。
- 评估：方法版本登记了 28 个评估键的判据，激活后公开，改动要发布新版本并重跑。评估 11 个场景，每个至少 50 次有效审计（建议先排 55 次）。按层计的键（`honest/l1`、`honest/l0`、`honest/lineup` 及各替换场景的 `/l1`、`/l0`）只数该层有效的审计，其余在证据包里列为 `not_applicable_run_ids`、在评估条目里记为 `not_applicable`；诚实场景这三个键不够 50 次就补跑诚实场景。用 `count_batch_use: false`，并在批次启用后 `batch_max_days` 天内跑完。
- 预算：实验实例没有复核审计，把 `confirm_reserve_share` 设为 0。默认的 0.25 会把端到端上限的四分之一留给复核审计，评估运行只能用其余部分（默认 5 美元里的 3.75 美元）。美元上限按「记账金额」定，不按实际花费：替身的回答按声称模型的单价记账，所以记账金额比实际花费高。评估期间把 `daily_e2e_usd_budget` 和 `daily_reference_usd_budget` 调高，让整批评估能在批次启用后 `batch_max_days` 天内跑完；默认上限通常不够。
- 只有 `probe_aware` 带填充请求：要求 `filler_ratio` 为 0.25、当前方法版本带填充规则，实验实例上要有够这批运行用的启用语料，否则创建时被拒；运行开始时语料不够就以 `fillers_unavailable` 取消，什么都不发。对手的分类器用另生成、不启用的一份语料训练。
- 场景参数清单：第一次评估运行之前，把清单（规范 JSON，`schema` 为 `fp-eval-manifest/v1`，写声称模型、各场景替身、粘性掺假比例、隐藏提示词、伪造 usage 方式、对手分类器和阈值、计划次数）的 SHA-256 用 `POST …/log/annotations` 记到方法条目上，请求体 `{"target_log_index":<方法条目序号>,"note":"eval_manifest sha256:<64 位十六进制>"}`，每个方法版本和声称模型只记一次。导出证据包时在地址里加 `&manifest=<清单原文的 base64url，不带 =>`；证据包（`fp-eval-bundle/v2`）带上清单原文和这条注释，导入和 `fpverify verify-eval` 都核对哈希、注释的对象和时间（不晚于任何一次运行的开始）。模型名只写在这份清单里，不进仓库。
- `fake_usage` 要求声称模型的基准有 token 分帧（见「审计账号与审计目标」里的分帧测量），否则创建时被拒。
- 只评估一个声称模型，结论只覆盖这一个厂商和协议；不要只凭它把其他厂商模型的某一层改成硬证据。
- 用 `fpverify verify-log` 读实验实例时加 `--rekor-log-id d32f30a3c32d639c2b762205a21c7bb07788e68283a4ae6f42118723a1bea496`（只有 `verify-log` 有这个参数，`verify-entry`、`verify-batch`、`verify-eval` 加了会报参数错误）；实验实例在本机用 http 时加 `--allow-http`（只允许回环地址）。

### 关闭

把 `enabled` 改回关：不再安排定期快速检测（已排好的到点时取消，不发请求），不再开始新的审计、复核、诊断和漂移复查，正在运行的审计在下一次检查时停止发送；用户页上已有的结果按有效期照常显示或过期；之后重新打开时，停住的运行记为 `interrupted` 结束。透明日志初始化之后，检查点、锚定和题库批次的退役与揭示照常运行，已承诺的批次到期仍会公开，日志不会因为关闭而中断。

### 暂不做的事项与保留名

1. 探针伪装：`disguise_enabled`、`disguise_version`，已决定暂不做，探针按原样发送。
2. 推理强度固定检查和长上下文检查：`effort_pin_check_enabled`、`effort_pin_checks_per_model_per_day`、`long_context_check_enabled`、`long_context_checks_per_model_per_day`、`long_context_input_tokens`，已决定暂不做。
3. 审计账号定期轮换：`audit_account_rotation_days`，还没有决定，目前按需手动轮换。

共 8 个保留名，设置它们会被拒绝。填充请求、评估、预算单位和预算日都已决定，见上面各小节。

### 需要确认的选择和已知限制

- 端到端路径上 L1 只记标记、LINEUP 只作参考、L0 型号不符只记标记；改成硬证据要发布新的方法版本，并引用已导入的诚实场景评估。
- 渠道诊断默认 5 / 1，会产生上面说的「Model test」消费记录和排行数据；公开条目里有渠道标签。
- 通知只发给 root（「通知管理员」的含义）；`channel_reject` 按渠道和模型去重。一次连续出现很多不通过时，10 分钟 2 条的限制仍可能丢掉第 3 条，丢掉的不记为已发，同一渠道和模型下次不通过时会再通知。
- 题库启用要等锚定，第一次最多约一天；分帧测量约 0.004 美元；证据包只存哈希，文件由运维存档。
- 被动统计：关机时不补写，重启最多丢 60 秒样本；「疑似填充」用启发式判断；`passive_channel_diagnosis` 默认关。
- 派生的基准会重新校准；登记时空的选项题答案也记为无效；生成登记计划不再自动激活方法版本。
- 两道防误判关口（见上）是第 2 阶段后来加的，参数写在方法版本里，不能用设置关掉。代价：基准 24 小时内没核对过时，复核最多要多等 8 小时、多花一次漂移复查的参考源费用；参考源的有效回答太少的模型可能一直登记不出能启用的基准，这样的模型不审计。
- 数据密钥没有重新加密或更换的功能（见「密钥轮换」），泄露后只能用新的 origin 和新密钥重开一份日志，目前没有现成步骤。
- **管理员重置审计账号的密码：只能发现，不能阻止。** 普通管理员默认有「充值与订阅管理」的查看权限（`billing:read`），可以重置普通用户的密码，再登录读出令牌；发生后审计以 `audit_account_tampered` 停止并通知 root。要避免，就在权限表里取消这些管理员的这项查看权限，或把他们设为副管理员（第十七节）；否则接受这个风险。
- 填充请求的局限（见「填充请求」）。
- 「每 N 天」的局限（见「每 N 天审计一次」）。
- 美元金额按单价估算，不是实际现金流（代理商折扣、缓存折扣不计）。
- 评估只覆盖一个声称模型。
- 没有测试过 ClickHouse、MySQL 5.7.8；快速检测作为默认的迁移（两列和回填）在 MySQL 5.7.44、8.0.46、8.4 和 PostgreSQL 9.6、16.15、17 上测过（8.0.46 和 16.15 上是完整的升级实测）。
- **快速检测的局限**：分辨不了同一家里相近的型号（同一代不同大小，有的系列连相邻几代）；Claude 只分新旧分词器，GPT 在 lite 探针组上只看上游自报的型号，deepseek/qwen/glm 只到系列；站点路径的 Gemini 替换不能指控；渠道映射成带厂商前缀的云平台 ID 这类判定对象解析不了的 ID 时，映射检查当作「没有不同」；名字没写明型号的永远无法核对；映射到身份不同型号的名字（如 `-vip` 后缀）永远不显示一致也不指控、每日计划不排，要核实就开深度对比；价格未知的名字不安排定期检测；名字多、预算少时一轮可能超过有效期（卡片显示「结果已过期」）；已复核的不一致在名字的检测都关掉后会一直带着旧日期显示，直到在不同的两天各通过一次、记录按保留期（`quick_check_retention_days`）删除，或删除这个名字。
- 每个节点各自缓存用户页列表，其他节点最多晚 2 分钟看到变化；root 在控制台能看到下次检测时间，作弊的运营者可以据此掐时间（和深度对比一样）。

**升级与回滚：** 只新增表、列和索引（共 26 张 `fp_*` 表；第 2 阶段新增 10 张表，第 1 阶段已有的表新增 68 个列、6 个索引；从上一个版本升级时只新建 `fp_filler_corpora`、`fp_filler_items` 两张表，`fp_audit_targets` 多一列 `audit_interval_days`；按站点模型名审计的版本给 `fp_audit_targets` 再加 `baseline_model_key`（默认空）和 `relay` 两列，`relay` 可为空，旧行读作 false，保存目标时写入），启动时自动迁移，重复启动不再改表；总开关默认关，现有行为不变。**快速检测作为默认的版本**：`fp_quick_checks` 加 `reading`、`accuse_key` 两列；`quick_check` 为空的旧目标改为开一次（保存过「关」的保持关。上一个版本的一键准备基准和单个添加默认存的就是「关」，所以在上一个版本里加的名字升级后快速检测都是关的：开着深度对比的继续只做深度对比；只在等基准的什么检测都不跑、用户页也不列，概览把它们和其他没开任何检测的名字一起算进 `names_not_audited`，「概览」页一键给它们全部开启快速检测。**升级后到「概览」页看一眼这条提示**。升级不把保存过的「关」改成开：上一个版本的多选添加默认勾着快速检测，「快速检测」页和编辑框也能逐个关掉，存下的「关」多半是 root 自己选的，数据库分不出哪些是一键准备基准默认存的，一律改开会让 root 排除掉的名字开始花钱。想让开着深度对比的旧名字也做快速检测：在站点模型名表里按「快速检测：关」筛选，全选匹配项后用批量操作「参与定期快速检测」）；定期快速检测现在还要总开关 `enabled` 开着（上一个版本里总开关关着也会跑每日快速检测的实例，升级后要打开总开关才继续）；`quick_check_enabled` 默认改为开：没保存过它的实例，总开关开着时升级后开始定期快速检测，每天最多花 `quick_check_daily_usd_budget`（默认 1 美元，约每月 30 美元），第一次安排时 root 收到一次通知；快速检测的结果开始显示在用户页（如果打开了），开着快速检测的中转名字显示快速检测的结果而不是「中转线路」；升级前写的快速检测记录永远不指控（最新读数是旧的强读数的名字会先复测）；`quick_check_public` 去掉（保存会被拒绝，旧值被忽略）；新建名字不再默认开深度对比。回滚到旧版本时新表、新列和新设置行被忽略（`confirm` 行在旧版本里按非每日检测运行；数据库里留着的 `quick_check_public` 在旧版本里重新生效；回填成开的目标只在旧版本自己的 `quick_check_enabled` 开着时进入每日检测），token 上限回到旧默认值，填充请求停发；已初始化的透明日志在回滚期间不追加检查点、不锚定，升级回来后接着用（期间可能收到锚定超时的通知）。

## 二十六、反向代理缓存与「跳到别人账号」：定制版做了什么

起因：api.eppppp.top 前面的宝塔反向代理开了「缓存」。它忽略后端的 Cache-Control，只按网址缓存，把一个用户的「我的资料」等接口原样发给了下一个打开同一页面的人（详见事故报告）。定制版从三层防止再次发生。

**1. 个人数据接口禁止任何共享缓存**

- 范围：`/api` 下所有接口；`/dashboard/billing/*`、`/v1/dashboard/billing/*`；JS 任务插件的所有路由（含查询任务的 GET，例如 `/suno/fetch/:task_id`、`/v1/videos/text2video/:task_id`、`/v1/query/video_generation`、`/v1/files/retrieve`、`/ent/v2/tasks/:task_id/creations`、`/v1beta/models/:model/operations/:task_id`、`/xai/v1/videos/:id`，以及不在 `/api` 路由组里的 `/api/v1/tasks/:task_id`、`/api/v3/contents/generations/tasks/:task_id`，和它们的 `/{插件 key}` 副本；插件自己不能设置缓存头）；按 API Key 回答的 GET：`/v1/models`（含 `/:model`）、`/v1beta/models`、`/v1beta/openai/models`、NovelAI 的 `/user/subscription` 与 `/user/data`（含 `/v1` 前缀）、`/mj/task/:id/fetch` 与 `image-seed`（含 `/:mode/mj`）、`/v1/video/generations/:task_id`、`/v1/tasks/:key` 及其 artifacts、`/v1/responses/:response_id`、`/v1/videos/:task_id` 及 `content`。
- 这些响应都带：`Cache-Control: no-store, no-cache, must-revalidate, private, max-age=0`、`Pragma: no-cache`、`Expires: 0`、`Vary: *`、`X-Accel-Expires: 0`、`CDN-Cache-Control: no-store`、`Surrogate-Control: no-store`。nginx 遇到 `Vary: *` 一律不存，宝塔两种缓存模板都没有忽略 `Vary`；`X-Accel-Expires: 0` 只对老模板有效（nginx 默认不把它转给浏览器）；后两个给 CDN 看。
- 例外（公开内容，代理可以缓存）：`/api/notice`、`/api/about`、`/api/user-agreement`、`/api/privacy-policy`、`/api/home_page_content` 仍是 `ETag` + `Cache-Control: no-cache` + `Vary: Accept-Encoding`；透明日志公开时 `/api/fingerprints/log/*` 仍是 `public, max-age=…`；强制弹窗公告（第二十七节）的弹窗内容 `GET /api/notice/popup` 也是 `ETag` + `Cache-Control: no-cache` + `Vary: Accept-Encoding`，公告图片 `GET /api/notice/image/<sha256>.<扩展名>` 成功和 304 时是 `Cache-Control: public, max-age=31536000, immutable` + `ETag` + `Vary: Accept-Encoding`（地址就是图片内容的哈希），找不到（404）或读取失败（500）时和其它接口一样禁止缓存。`/api/status` 等其它公开接口现在也不让代理缓存，负载影响可以忽略。任务插件图标（要插件查看权限，见第二十八节）不再被浏览器复用。

验证（任意机器，只读）：

```bash
curl -s -D - -o /dev/null -H 'Accept-Encoding: gzip' https://<域名>/api/user/self \
  | grep -iE '^(cache-control|vary|cdn-cache-control|surrogate-control):'
# 应有 vary: * 和含 no-store 的 cache-control
curl -s -D - -o /dev/null https://<域名>/api/notice | grep -iE '^(etag|cache-control|vary):'
# 应有 etag、cache-control: no-cache、vary: Accept-Encoding
```

**2. 前端只接受本人的数据**

- 登录后台的接口响应带 `X-Auth-User-Id: <用户编号>`，匿名请求和公开接口不带。前端发现编号不是当前登录的人时（没登录的请求收到带编号的响应也算，例如被缓存的模型广场 `/api/pricing`），读取请求先加随机参数 `_nc` 重试一次（写请求不重发，直接拒绝）；仍不对就丢弃数据、清空页面缓存，并提示「网络中间层返回了其他账号的数据，已被拦截。请联系站长。」看到这句提示，说明还有一层代理或 CDN 在缓存 `/api`，要立刻关掉。
- 读取「我的资料」时还会直接核对返回的用户编号（旧节点不带这个头时也有效）。保存通知设置、侧边栏设置前，如果页面上的资料不属于当前账号，不保存，提示刷新页面。通知设置、侧边栏设置读取失败（网络错误、限流、服务器错误，或资料因不属于当前账号被拦截）时只显示「加载设置失败」和「重试」，不显示默认表单和开关、也不能保存，不会用默认值覆盖已保存的设置，也不会误报「不属于您的账号」。
- 同一浏览器的另一个标签页登录了别的账号时，本标签页不再静默换成那个账号、也不再把刚才的操作重发一遍：它会刷新，并提示「此浏览器现已登录为 XX，此标签页中的原账号已退出」。页面有未保存的修改时浏览器会先问要不要离开，选了取消，本标签页保持退出状态并弹窗「登录的账号已变更」，可以「刷新页面」或「去登录」；刷新或重新登录之前，本标签页不会用浏览器里另一个账号的会话刷新登录，也不会重发请求。切回标签页、浏览器从后退缓存恢复页面时也会检查。在这种标签页里点「退出」，只退出本标签页，不会退出另一个账号。

**3. 第三方登录（OAuth）绑定发起的浏览器**

- 通过 GitHub、LinuxDO、OIDC、Discord、Telegram 或自定义 OAuth 登录、绑定、验证时，`POST /api/oauth/state` 会下发 Cookie `new_api_oauth_binding`（HttpOnly、SameSite=Lax、Path=/api/oauth、10 分钟；`SESSION_COOKIE_SECURE=true` 时带 Secure）。数据库里的流程只存它的 SHA-256。回调 `GET /api/oauth/:provider` 必须带上发起时的 Cookie，否则返回 403 `OAUTH_BROWSER_MISMATCH`「此授权不是在当前浏览器中发起的，请在当前浏览器中重新开始。」，流程不被消耗。服务器日志记一行（不含 code、state 或 Cookie），绑定失败还写进安全审计。
- 效果：把没走完的登录回调链接发给别人，别人打开不会登进你的账号；在 App 内置浏览器里开始、到系统浏览器里完成，也会被拒，需要在同一个浏览器里重新开始。
- 前端只完成本标签页发起的登录回调（发起时记在本标签页的 sessionStorage 里；否则提示「此登录链接不是在当前浏览器标签页中发起的」，不发请求；浏览器禁用 sessionStorage 时登录回调也会这样被拒）；已经登录时打开登录回调，会先问「切换账号？」。带微信验证码的链接 `/oauth?provider=wechat&code=…` 在已登录时也会先问。
- 多节点：校验只用数据库里的流程和浏览器带来的 Cookie，节点之间不需要共享内存或密钥，同一站点的多个节点照常工作。
- 一个站点有多个域名时（例如 api.eppppp.top 经宝塔反代、api.dzzi.org 直连同一个站点）：Cookie 只属于发起登录的那个域名（不设 Domain），前端的标记也只在这个域名的本标签页里，所以第三方登录必须从登记为回调地址的域名发起，通常就是「系统设置 → 服务器地址」（ServerAddress）。GitHub、LinuxDO 的授权链接不带 redirect_uri，提供方总是跳回 OAuth 应用里登记的那一个回调地址：在其它域名上点「使用 GitHub/LinuxDO 登录」，会跳到登记的域名，然后被拒绝（后端 403 `OAUTH_BROWSER_MISMATCH`，前端提示「此登录链接不是在当前浏览器标签页中发起的」）。以前这种登录会在登记的域名上成功，现在不会，这是绑定浏览器的必然结果。Discord、OIDC、Telegram 和自定义 OAuth 换取令牌时用的就是服务器地址，本来就只能从服务器地址那个域名登录。做法：网页登录统一用登记的域名，其它域名只给 API 客户端用（`/v1` 等），或者把其它域名的网页整体重定向到登记的域名；只在 nginx 里重定向 `/sign-in` 不够，前端站内跳转到登录页不经过 nginx。排查：服务器日志「已拒绝 OAuth 回调」一行里 host 是回调落在的域名，`binding_cookie=false` 表示浏览器没带任何绑定 Cookie，多半就是登录从另一个域名发起。
- 滚动升级：旧节点发起的流程没有绑定，新节点照常接受，并在日志里记一行「已接受没有浏览器绑定的 OAuth 流程」，最后一个旧节点停掉 10 分钟后就不会再出现。新节点发起的流程在旧节点上完成时，旧节点不检查。升级前就打开的页面发起的登录，回调时前端可能提示「此登录链接不是在当前浏览器标签页中发起的」，重新点一次登录即可。

**仍需运维注意**

- 不要给 API 域名整站开缓存；确实要缓存，只缓存 `/static/`（它本来就带一年的浏览器缓存）。
- 如果某层缓存连 `Vary` 也忽略，前端会丢弃别人的数据；加 `_nc` 重试拿到本人数据时不提示，所以没看到提示不代表没有这层缓存。这种缓存的请求到不了后端，仍必须关掉那层缓存。
- 未覆盖：微信验证码登录和其它 GET 登录完成接口仍是 GET（未登录的人打开带别人微信验证码的链接仍会登进那个账号）；同一主域名下被他人控制的子域名可以写入同名 Cookie（未使用 `__Host-` 前缀，因为 Cookie 限定在 `/api/oauth`）。

---

## 二十七、强制弹窗公告（每次发布每人弹一次，5 秒后才能关闭）

**是什么：** root 或有「系统设置：编辑」权限的管理员（第二十八节）在「系统设置 → 站点 → 系统公告」写好公告后点「发布为弹窗」，之后打开网站的每个人都会看到一次居中的弹窗：标题「系统公告」、发布时间、公告内容（Markdown 或 HTML，可带图片和链接，内容过长时在弹窗里滚动）和一个「我知道了」按钮。按钮前 5 秒不能点，倒计时结束后点按钮（或按 Esc）才算看过；倒计时期间关页面、刷新或跳走都不算，下次还会弹。「系统设置 → 控制台内容 → 公告」里的任意一条公告也可以发布成这个弹窗（见下面「从控制台公告发布」）；同一时间只有一个弹窗，最后一次发布生效，不管它来自系统公告还是控制台公告。每次发布每人只弹一次：

- 已登录用户按账号记录，换设备、换浏览器、换 IP 都不再弹（服务端 `notice_popup_acks` 表，每个用户一行）。已登录的页面在弹出前会先读一次 `GET /api/user/self`，所以一直开着的标签页也不会再弹这个账号已在别的设备上关掉的公告；这次读取失败时先不弹，下一次检查（见下面「开着的页面」）再判断。
- 未登录访客按浏览器记录（浏览器 localStorage），不按 IP、不做指纹；无痕窗口、清空浏览器数据或换浏览器会再看到一次。
- 未登录时关掉、随后在同一浏览器登录的第一个账号也算看过；之后在这个浏览器登录的其他账号仍会看到。
- 已在别的设备上关过的账号，换一个新浏览器打开登录页时还没登录，会以访客身份再看到一次；这次关掉同样算这个账号看过，登录后不再弹。

只有初始化、OAuth 回调（含微信验证码登录的完成页 `/oauth`）、聊天跳转页（`/chat2link`）和「系统设置」页面上不弹（编辑公告时不被打断，发布的人离开设置页后会看到自己发布的弹窗）；其它页面都弹，包括登录、注册、找回密码、重置密码和错误页（401、403、404、500、503 等），所以打开控制台地址被带到登录页的访客也会看到。

**开着的页面：** 开着且在前台的页面每分钟向服务端问一次当前的弹窗（`GET /api/notice/popup/state`），切回这个标签页时也立刻问一次，两次之间至少隔 15 秒；页面刚打开时不问（打开时已经读过 `/api/status`），切换页面也不问。发现新发布或改过的文字就重新读一次 `/api/status`，所以新发布的公告不用刷新、约 1 分钟内就会弹出；在后台的标签页不问，切回来时问。弹窗的文字、账号读取或渲染分块加载失败时不提示，下一次检查再试。手机上打开侧边栏时弹窗也在最上层，第一次点按钮就能点到。关掉后公告仍在顶栏铃铛里：系统公告在「通知」，控制台公告在「公告」（控制台公告面板开启时；显示的是现在保存的内容，发布后改过的话和弹窗里的不同）。关掉系统公告的弹窗会把「通知」标成已读；关掉从控制台公告发布的弹窗不改「通知」的已读状态。

**发布、保存与开关：**

- 「发布为弹窗」：保存当前编辑框里的公告（包括还没保存的修改）、打开弹窗开关并生成新的版本号，所有人（包括关过上一次的人）再看到一次。公告不能为空、不能超过 128 KB；这个上限只在发布时检查，「保存公告」照旧不限。
- 「保存公告」：只改文字，不再弹出。已经关过的人不会再看到；还没关的人看到的是改过的文字。
- 「以弹窗显示」开关（`console_setting.notice_popup_enabled`）：关掉后谁都不再弹；重新打开不会再弹给已经关过的人。从未发布过时开关不可用。
- 版本号（`console_setting.notice_popup_revision`，发布时刻的毫秒数）、发布时间（`console_setting.notice_popup_published_at`）、弹窗来源（`console_setting.notice_popup_source`：空表示系统公告，其它未知值也按系统公告；`announcement` 表示控制台公告）、快照（`console_setting.notice_popup_content`）和公告编号（`console_setting.notice_popup_announcement_id`）只能通过发布修改，`PUT /api/option/` 改这五个键会被拒绝。
- 从这里发布时，弹窗内容就是系统公告：发布会替换铃铛「通知」里的系统公告文字，不能同时保留一条常驻的系统公告和另一条一次性弹窗（要这样用，把一次性的内容写成控制台公告再发布）。从这里发布会把弹窗来源改回系统公告，替换掉之前从控制台公告发布的弹窗。
- 当前弹窗来自控制台公告时，这一节多一行「当前弹窗是 …（时间）从「控制台内容 → 公告」发布的公告，在这里发布系统公告会替换它。」；「保存公告」不影响这个弹窗，「预览弹窗」照旧预览编辑框里的系统公告。
- root 在权限表里取消了「系统设置：编辑」的管理员打开这一节是只读的：没有「保存公告」，「发布为弹窗」「插入图片」和开关不可用，粘贴或拖入的图片不上传，「预览弹窗」照常可用；接口也会拒绝（403）。

**从控制台公告发布：** 在「系统设置 → 控制台内容 → 公告」的公告列表里，每行的「⋯」菜单有「发布为弹窗」，确认后所有人（包括关过上一次的人）再看到一次，和系统公告的发布完全一样（同一个开关、版本号、每人一次、5 秒锁定）。

- 弹窗显示的是发布那一刻这条公告的内容（只有内容，不含「额外」那一栏）。之后改这条公告或删掉它，弹窗都不变；要更新弹窗就再发布一次（所有人会再看到一次），要撤下弹窗就关「以弹窗显示」开关。发布不改系统公告。
- 服务端发布的是已经保存的列表：列表有没保存的修改时「发布为弹窗」不可用，「保存设置」旁边会提示先保存；内容为空的公告也不能发布。
- 发布时带上页面显示的内容：页面落后于数据库时（别的管理员删了这条又加了一条，新公告用了同一个编号；或这个页面读到的是还没同步的节点），服务端发现这个编号下保存的内容不同就拒绝，提示刷新页面后再发，不会把没人确认过的内容弹给所有人。新加的公告不会用正在弹的那条公告的编号。
- 正在弹的那条公告在列表里带「弹窗中」标记；发布后改过内容时，标记下面会说明弹窗显示的是发布时的内容。公告页下方也有「以弹窗显示」开关，和系统公告那一节的是同一个设置。
- 弹窗和系统公告一样用严格模式渲染：数据看板和铃铛里能显示的内联样式、表单、iframe 等在弹窗里会被去掉，同站上传的图片和链接照常显示。
- 发布按公告编号找：编号是这条公告的 `id`（1 到 2^53−1 的整数），没有或不是这样的整数时用它在保存的列表里的位置（从 1 开始，按保存的顺序，不按发布日期）。前端读列表时用同样的规则，重复的编号会被改成「最大编号 + 1」并提示保存，保存后就不再重复。
- 只读的管理员（同上）在公告页不能发布、插入图片、改字数上限或拨开关（「添加公告」「删除」「保存设置」「已启用」照旧显示，接口会拒绝）。

**控制台公告的字数上限与图片：** 单条公告的字数上限原来固定 500，现在在公告页下方的「单条公告最多字符数」设置（`console_setting.announcement_max_length`），默认 2000，可设 1–20000；字数按 JavaScript 的字符串长度计（UTF-16 码元：中文一个字算 1，表情符号多数算 2），前端编辑框下方实时显示「已用 / 上限」。上限不能低于已保存的最长那条公告（服务端从数据库读列表检查），保存公告列表时也按数据库里保存的上限检查，保存时去掉空格存成整数；数据库里被手工改成范围外的值时按 2000 算。「额外」一栏最多 100 字、最多 100 条公告这两个限制不变。编辑框可以插入、粘贴或拖入图片，规则和系统公告的图片完全一样（见下面「图片」），每张图片插入的是一段约 185 个字符加文件名的链接，计入字数。数据看板的公告列表预览里图片显示为「[图片]」。注意：所有公告随 `/api/status` 发给每个访客、每次打开页面都发，上限设得越大、公告越多，这个响应就越大；保存列表时整个列表一次写进 `options` 表，100 条很长的公告（例如每条 20000 个汉字，约 6 MB）会超过 MySQL 5.7 默认的 `max_allowed_packet`（4 MB），保存会失败。

**图片：** 系统公告和控制台公告的编辑器都可以插入、粘贴或拖入图片：PNG、JPEG、GIF、WebP，单张最大 2 MB，每边最多 8192 像素、总共最多 2500 万像素（前端先把过大的截图压缩，GIF 不压缩）。服务端只认文件内容，不认文件名和 Content-Type，SVG、HTML 一律拒绝。图片按内容的 SHA-256 存在数据库 `notice_images` 表（base64，MySQL 上是 `longtext`），地址是 `/api/notice/image/<sha256>.<扩展名>`，任何人都能访问，响应带 `Cache-Control: public, max-age=31536000, immutable`（地址就是内容的哈希，CDN 和浏览器可以一直缓存，换图会得到新地址）、`X-Content-Type-Options: nosniff` 和带 `sandbox` 的 CSP；不存在的地址返回 404 且不缓存。每个节点在内存里缓存当前弹窗显示的文字引用的图片（弹窗来自控制台公告时是发布时的快照，否则是系统公告；最多 16 张、32 MB），这段文字一变就清空；其它图片每次从数据库读。每次发布（不论来源）时删除上传超过 30 天、且所有设置项（系统公告、控制台公告、弹窗快照、关于、首页内容等）都不再引用的图片；30 天内上传的不删（同一张图再上传一次会重新计时；正赶上发布时的清理也不会被删），浏览器和 CDN 已缓存的副本不受影响。公告里也可以引用外站 `https:` 图片，但访客的 IP 会被那个站点看到，对方也能换图，建议用上传的图片。

**MySQL 的 `max_allowed_packet`：** 2 MB 的图片存成约 2.7 MB 的 base64，一次写入要在 `max_allowed_packet` 以内（MySQL 5.7 默认 4 MB，8.0 默认 64 MB）。改小过这个值时上传会失败，需要改回至少 4 MB。

**接口：**

| 接口 | 谁能调用 | 说明 |
|---|---|---|
| `GET /api/status` 的 `notice_popup` | 公开 | `{revision, published_at, version}`；开关关闭、从未发布或弹窗显示的文字为空时没有这个字段。`version` 是弹窗显示的文字（系统公告或控制台公告的快照）SHA-256 的前 16 个十六进制字符 |
| `GET /api/notice/popup?r=<revision>&v=<version>` | 公开 | 弹窗内容 `{revision, published_at, version, content, source}`（`source` 是 `notice` 或 `announcement`），`Cache-Control: no-cache` + ETag + `Vary: Accept-Encoding`，支持 304（和 `/api/notice` 一样是第二十六节的公开内容例外）；没有生效的弹窗时 `data` 为 null。`r`、`v` 服务端不读，只让每个版本的地址不同 |
| `GET /api/notice/popup/state` | 公开 | 开着的页面每分钟问一次的当前弹窗：`{revision, published_at, version}`，和同一节点 `/api/status` 的 `notice_popup` 完全相同（同一个函数、同一份内存设置，不读数据库）；没有生效的弹窗时 `data` 为 null。显示横幅公告时在 `data` 旁边多一个 `banner` 字段（第三十五节）。没有横幅时约 100 字节，禁止缓存头和 `/api/status` 一样（`Cache-Control: no-store, …`、`Vary: *` 等），不带 ETag、不回显 `X-Auth-User-Id`，不是第二十六节的公开内容例外：地址永远不变，被代理缓存住就看不到之后的发布。负载：每个在前台的标签页每分钟一次，计入 `GLOBAL_API_RATE_LIMIT`（默认每 IP 每 180 秒 360 次），很多用户共用一个出口 IP（公司、学校）的站点可能要调高；被限流时页面不提示，下一次再问 |
| `GET /api/notice/image/:name` | 公开 | 图片。地址就是内容的 SHA-256，成功和 304 带 `Cache-Control: public, max-age=31536000, immutable` 和 ETag，代理和 CDN 可以缓存；找不到（404）或读取失败（500）时按第二十六节禁止缓存 |
| `POST /api/option/notice/popup` | 要「系统设置：编辑」（`option:write`），和 `PUT /api/option/` 保存一般设置项相同：root、管理员和副管理员默认都有，root 在权限表里取消了这一格的管理员得到 403；个人访问令牌要 `option:write` 范围（见第二十八节） | 发布，请求体二选一：`{"notice": "..."}` 保存并发布系统公告（同时把弹窗来源改回系统公告）；`{"announcement_id": N}` 发布已保存的控制台公告列表里编号为 N 的那条的快照（编号规则见「从控制台公告发布」，服务端从数据库读列表），不改系统公告；可加 `"expected_content": "..."`（控制台总会带上页面显示的内容），保存的内容和它不同时返回 409 `The announcement has changed since this page was loaded. Refresh the page and publish again.`。两个字段都给、都不给、`announcement_id` 不是正整数、`expected_content` 和 `notice` 一起给时返回 400 `Invalid parameters`；找不到这个编号 400 `The announcement was not found. Save the announcement list first.`；多条公告编号相同 400 `Several saved announcements have ID {{id}}. Save the announcement list again, then publish.`；内容为空或超过 128 KB 和系统公告一样拒绝。返回 `{revision, published_at, version}`；审计 `notice_popup.publish`，参数 `{revision, source: "notice"}` 或 `{revision, source: "announcement", announcement_id}` |
| `POST /api/option/notice/image` | 同上 | 上传，请求体是图片原始字节，返回 `{url, hash, mime_type, size, width, height}`；审计 `notice_popup.image_upload` |
| `POST /api/user/notice_popup/ack` | 已登录用户（只认浏览器会话，个人访问令牌不能调用） | 请求体 `{"revision": <版本号>}`；只记录当前版本，旧版本返回 `recorded: false`；和其它登录后接口一样带 `X-Auth-User-Id` 和禁止缓存头 |

`GET /api/user/self`、登录和刷新登录状态返回的用户数据多了 `notice_popup_seen_revision`（这个账号最后关掉的版本，没有时为 0）。

**多节点：** 六个设置项（`console_setting.notice_popup_enabled`、`console_setting.notice_popup_revision`、`console_setting.notice_popup_published_at`、`console_setting.notice_popup_source`、`console_setting.notice_popup_content`、`console_setting.notice_popup_announcement_id`）、系统公告文字和控制台公告列表按原有的选项同步传播，通常约 3 秒（节点同步每 3 秒检查一次；同步任务写入失败时由每 `SYNC_FREQUENCY` 秒的全量重载兜底）；从控制台公告发布和改字数上限时，服务端从数据库读已保存的列表，保存公告列表时从数据库读已保存的上限，刚在别的节点保存的也算。确认接口在本节点的版本号和请求不同时会再读一次数据库，刚在别的节点发布的版本也能记下。版本号只增不减（取发布时的毫秒时间和已知最大版本号加一中较大的），节点之间的时钟偏差不会让一次发布失效；是否弹出按版本号是否相等判断，开着的页面只是忽略比它见过的更旧的版本号（来自还没同步的节点，或还没检查的另一个标签页），所以不会在新弹窗之后又弹出旧的，也不会把别的标签页关掉的新弹窗再弹一次。不支持弹窗来源的旧版本节点会忽略来源、把系统公告当作弹窗内容，所以所有节点要升级到同一版本（和其它功能一样的多节点规则），滚动升级期间不要从控制台公告发布弹窗。

**已知限制：** 5 秒锁定只在浏览器里实现，改前端代码可以绕过，服务端不检查；开着的页面最多约 1 分钟后才弹出新发布的公告（每分钟检查一次，切回标签页时立刻检查，两次至少隔 15 秒），在后台的标签页不检查；两个节点在同一毫秒发布可能得到同一个版本号；几乎同时在两个节点发布时，后写入的版本号可能更小，已经读到前一个的开着的页面要刷新后才弹出后一个。

**升级与回滚：** 只新增两张表 `notice_images`、`notice_popup_acks`（启动时自动创建），不改已有的表；弹窗的设置项发布过才写入 `options` 表。在 SQLite、MySQL 5.7.44 和 8.0.46、PostgreSQL 9.6.24 和 16.15 上测过新建和从上一版本升级，重启时不再执行任何 DDL。回滚到旧版本时两张表和三个设置项被忽略，不再弹窗，铃铛里的公告不受影响；不再需要时可手动删除两张表。

控制台公告发布为弹窗、插入图片和字数上限：没有数据库结构变化，没有新表；新增四个设置项 `console_setting.announcement_max_length`、`console_setting.notice_popup_source`、`console_setting.notice_popup_content`、`console_setting.notice_popup_announcement_id`，保存或发布过才写入 `options` 表。升级后已有站点的弹窗来源是空（系统公告），行为不变；单条控制台公告的上限从固定 500 变成默认 2000。回滚到上一版本时这四个键被忽略：如果当前弹窗来自控制台公告，旧版本会在同一个版本号下把系统公告弹给还没关过的人，所以回滚前先关掉「以弹窗显示」或从系统公告重新发布一次；旧版本保存控制台公告时又按 500 字检查，超过 500 字的公告要先缩短才能保存列表。

任意页面都弹、开着的页面每分钟检查（本次更新）：没有数据库结构变化，没有新设置项，只新增公开接口 `GET /api/notice/popup/state`（不读数据库）。滚动升级时，旧前端不会调用它；新前端连到还没升级的节点时这个接口返回 404，页面不提示，那次检查当作没有回答，行为和升级前一样（新发布要刷新页面或切回标签页且状态超过 5 分钟才弹，加载失败的弹窗这次打开页面不再弹）。回滚安全：旧版本前端不调用这个接口，在登录、注册、找回密码和错误页上重新不弹。

---

## 二十八、管理员权限：除兑换码和支付网关外的全部控制台

**是什么：** 管理员（`users.role = 10`）现在可以用控制台里除下面两处以外的全部功能：

1. **兑换码**：页面、列表、新建、编辑、删除、导出和所有 `/api/redemption/*` 接口；
2. **系统设置 →「计费与支付」→「支付网关」**：这一节和它编辑的所有设置项（Epay、Stripe、Creem、Waffo、Waffo Pancake 的商户号、密钥、证书、回调地址、价格和金额档位、支付合规确认的记录，以及紧跟在它后面、同权限的「充值活动」一节，见第三十一节），任何接口（`GET`/`PUT /api/option/`、批量保存、Waffo Pancake 的 5 个接口、`POST /api/option/payment_compliance`）都不会对管理员返回或接受它们。`/api/status` 和钱包页 `/api/user/topup/info` 给所有用户的价格、最低充值和支付方式不变，它们是用户充值界面要用的。

以前只有 root 能用、现在管理员也能用的：其余全部系统设置（登录方式、OAuth/OIDC、自定义 OAuth、Passkey、邮件/SMTP、Worker 代理、SSRF 防护、控制台内容（含控制台公告发布为弹窗和字数上限）、系统公告（含发布为弹窗和上传公告图片，见第二十七节）、日志维护、性能、模型审计设置等）、任务插件和请求处理、系统信息、性能、系统任务、模型审计、查看渠道完整密钥（照旧要两步验证或 Passkey 二次验证，没绑定的管理员看不了）和创建渠道、改密钥/Base URL 等敏感修改，以及使用日志、任务、审计日志里的上游诊断（`root_info`）和数据看板的节点、令牌维度（看板还要有「全站用量总计」，见第五十一节）。

**root 可以逐项取消：** 这些能力都是「用户」→ 编辑管理员 → 权限表里的格子。管理员默认勾上的：系统设置（查看、编辑）、插件（查看、编辑）、运维（查看、编辑）、模型审计（查看、编辑）、渠道管理（全部五项，含「编辑敏感设置」「查看完整密钥」）、任务插件（绑定）、审计日志（查看）、充值与订阅管理（查看、管理）、详细日志（查看，见第五十一节）。默认不勾的：兑换码（查看、管理）、支付网关（查看、编辑）、全站用量总计（查看，见第五十一节）。root 在某个管理员的权限表里勾上兑换码或支付网关，这个管理员就能用；副管理员的权限表里没有支付网关这一行，接口也拒绝给副管理员。root 以前单独给某个管理员取消过的格子，升级后仍然取消。被取消「编辑敏感设置」的管理员，1.0 起也看不到渠道的代理、系统提示词、参数覆盖、请求头覆盖和大部分设置，模型、分组、优先级照常能看能改。

**仍然只有 root 能做的**（否则管理员可以给自己加回上面两处）：

- 改任何用户的角色：提升、降级、设为副管理员、设为管理员；
- 编辑管理员的权限表；
- 新建管理员或 root；编辑、禁用、删除其他管理员和 root，重置他们的密码、两步验证、Passkey；
- 查看 root 的账号详情；root 自己操作产生的审计记录对管理员不可见；
- 查看用户从哪些 IP 调用（见第四十九节），以及它的两个设置项：管理员在设置里看不到，权限表里也没有可以勾的格子；
- 打开、关闭和删除某个用户的详细日志（见第五十一节）。

**登录设置复核（保护 root 和管理员账号）：** 管理员现在可以改 OIDC、自定义 OAuth、微信登录、邮件发送（SMTP / Resend）和服务器地址（`ServerAddress`）。OIDC 和自定义 OAuth 登录的身份就是所配置的用户信息接口返回的内容（不校验 ID Token 签名），微信登录信任 `WeChatServerAddress` 的回答，找回密码的链接靠邮件发送和 `ServerAddress`，改了这些就可能冒充 root 或被 root 单独授权过兑换码、支付网关的管理员登录，或者收到他们的重置链接。所以：

- 权限低于 root 的人（管理员、副管理员）改了下面任何一项的值（存的值和原来不同），或者新建、修改了自定义 OAuth 提供商，系统在同一次保存里把新设置项 `PrivilegedSignInReviewRequired` 设为 `true`，并写一条审计记录：`oidc.client_id`、`oidc.client_secret`、`oidc.well_known`、`oidc.authorization_endpoint`、`oidc.token_endpoint`、`oidc.user_info_endpoint`、`WeChatServerAddress`、`WeChatServerToken`、`EmailProvider`、`SMTPServer`、`SMTPPort`、`SMTPAccount`、`SMTPFrom`、`SMTPToken`、`SMTPSSLEnabled`、`SMTPStartTLSEnabled`、`SMTPInsecureSkipVerify`、`SMTPForceAuthLogin`、`ResendApiKey`、`ResendFrom`、`ServerAddress`。root 自己改不会触发，删除自定义 OAuth 提供商也不会；
- 它为 `true` 时，**角色是管理员或 root 的账号**：OIDC、自定义 OAuth、微信登录被拒绝（提示「在 root 检查登录设置之前，管理员账号暂时不能用这种方式登录」，审计里是 `user.login_failed`，原因 `privileged_review_required`），收不到找回密码邮件（页面照常显示已发送，不暴露账号是否存在，审计里的结果是 `privileged_review_required`；之前已经发出的链接照常可用）。OIDC 和自定义 OAuth 的回调先核对发起登录的浏览器（第二十六节），别的浏览器打开回调直接得到 `OAUTH_BROWSER_MISMATCH`，不会走到这里的暂停，也不记这条审计。GitHub、Discord、LinuxDO、Telegram 登录和普通用户不受影响；
- 只有 root 能把它改回 `false`：在「身份验证」或「运营 → 邮件与通知」页顶部的提示里点「标记为已检查」（前端分支），或调用 `PUT /api/option/`，请求体 `{"key":"PrivilegedSignInReviewRequired","value":false}`。管理员调用这个键返回 403「只有 root 可以修改此设置」；
- 万一所有能用的 root 登录方式都被暂停（例如 root 只能用 OIDC 登录），在数据库里直接清掉再等一个 `SYNC_FREQUENCY` 或重启：

```sql
-- MySQL
UPDATE options SET value = 'false' WHERE `key` = 'PrivilegedSignInReviewRequired';
-- PostgreSQL
UPDATE options SET value = 'false' WHERE "key" = 'PrivilegedSignInReviewRequired';
-- SQLite（两种引号都可以）
UPDATE options SET value = 'false' WHERE "key" = 'PrivilegedSignInReviewRequired';
```

  清掉之前先检查上面那些设置项和自定义 OAuth 提供商是不是你认可的值。这一行在第一次被写入时才出现，升级本身不写。

**附加限制：**

- 「计费与支付」各节（额度、货币与显示、模型定价、NovelAI 定价、分组价格、分组准入、分组计费、签到奖励）的设置项，要同时有「充值与订阅管理：管理」才能保存；模型定价的批量修改、一键转换、重置倍率，以及删除模型时一起删除定价也一样。副管理员能看不能改；
- 「清理历史日志」要同时有「运维：编辑」和「充值与订阅管理：管理」（它会删除充值日志）；
- 审计日志里兑换码相关的记录要「兑换码：查看」、支付网关相关的记录（Waffo Pancake 和支付合规接口、保存支付网关设置项）要「支付网关：查看」才显示；
- 上游价格同步里引用渠道的来源（渠道 ID 为正数）一律用渠道自己保存的 Base URL 请求，不再用请求里填的地址，渠道密钥只会发到它自己的上游；
- 自定义 OAuth 的「自动发现」由管理员发起时只能访问公网地址的 https 443 端口（root 不受此限，内网 IdP 由 root 配置）；
- 页脚 HTML 由前端净化后显示（前端分支）。

**访问令牌（个人访问令牌）：**

- `option:*`、`plugin:*`、`ops:*` 三组范围名不变，已有的 root 令牌继续可用，现在管理员也能创建（在控制台的「管理」分组里，不再有单独的「系统」分组）；
- **模型审计接口**（`/api/fingerprints/admin/*`，以及没有公开时的 `/api/fingerprints/log/*`）改用新范围 `model_audit:read` / `model_audit:write`，`ops:*` 不再有效。**只带 `ops:*` 的旧令牌（包括给 `fpverify` 用的令牌）要在「安全设置 → 访问令牌」里编辑，加上 `model_audit:read`（写操作要 `model_audit:write`）**；
- **Waffo Pancake** 的 5 个接口从 `option:*` 改为 `payment_gateway:read` / `payment_gateway:write`，默认只有 root 能授予；
- 管理员不能再给令牌授予 `redemption:*` 和 `payment_gateway:*`（root 单独授权过的管理员除外）；以前的管理员令牌带着 `redemption:*` 调兑换码接口会得到 403。

**升级：**

- 不改表结构，不需要迁移数据。主节点（没有设置 `NODE_TYPE=slave` 的节点）每次启动时核对 `casbin_rule` 里 `role:admin` 的行，有不同才改：删掉兑换码的 2 行，加 12 行（系统设置、插件、运维、模型审计各 2 行，渠道「编辑敏感设置」「查看完整密钥」2 行，任务插件绑定、审计日志查看各 1 行），共 17 行（第五十一节的「详细日志」又加 1 行，共 18 行）；`user:<ID>` 的单独权限行和副管理员标记（`ptype='g'`）不动；
- **先升级主节点，再升级从节点。** 新版本只认代码里仍列为默认的角色权限：主节点重写之前，已升级的从节点上管理员马上看不到兑换码，新开放的功能要等主节点写入后下一次同步（`SYNC_FREQUENCY` 秒）才能用；还在跑旧版本的节点在主节点重写后同样看不到兑换码，系统设置等仍然只让 root 进；
- 想让某个管理员继续管理兑换码（或支付网关）：root 在他的权限表里勾上对应格子；
- 查看管理员角色现在的权限行：

```sql
SELECT v1, v2 FROM casbin_rule WHERE ptype = 'p' AND v0 = 'role:admin' ORDER BY v1, v2;
```

**残余风险（业主已知并接受，这里没有缓解）：** 管理员能通过 OIDC、自定义 OAuth、微信和邮件设置冒充或重置普通用户的账号，管理员和 root 账号只有上面的登录设置复核保护；OIDC 和自定义 OAuth 仍不校验签名的 ID Token（OWASP ASVS 6.8.2 未满足，已记录）。管理员还可以关闭密码登录、Passkey、登录锁定和验证码（可能把 root 锁在外面，或在线猜 root 的密码）；改 Passkey 的 RP ID（root 的 Passkey 失效）；关闭 SSRF 防护（服务器端抓取能访问内网）；改 Worker 代理（经代理的请求可被截获）；添加会把用户 API Key 带出去的聊天预设；上传能看到渠道密钥和全部转发流量的任务插件、请求处理插件；把 `fingerprint_setting.e2e_base_url` 指到自己的地址（审计账号的令牌会发过去）；轮换透明日志密钥；删除使用日志（有审计记录，副管理员不能删）。另外，上游价格同步里请求自填地址（不引用渠道）的来源仍由服务器直接请求，不经 SSRF 防护（不带渠道密钥）。**建议每个 root 账号都绑定两步验证或 Passkey。**

---

## 二十九、用户使用限制（禁止某些用户使用某些分组 / 某个系列的模型）

**在哪设置：** 「用户」→ 某个用户的「编辑」→「使用限制」（只在编辑时显示，新建用户时不能设置）。root 可以给任何人设置，包括自己；管理员只能给普通用户设置（和编辑用户的其他字段一样）。用户列表里有限制的用户在状态旁显示「受限」，鼠标移上去显示禁止了几个分组、几条模型规则。保存时审计日志的「修改用户」记录写明改了使用限制以及两项的数量，不记录具体内容。

**两项内容：**

| 项 | 含义 |
|---|---|
| 禁止使用的分组 | 从现有分组里选，不能选 `auto`，也不能选该用户当前所在的分组（要禁止就先改他的分组）。最多 50 个 |
| 禁止使用的模型 | 填关键词或带 `*` 的规则，回车添加。最多 100 条，每条最多 128 个字符 |

**模型规则怎么写：**

- 不带 `*` 的规则按「名称里包含」匹配：填 `claude` 会禁止 `claude-3-5-sonnet-20241022`、`anthropic/claude-3-opus`、`us.anthropic.claude-sonnet-4`、`Claude-Opus-4` 等所有名称里带 claude 的模型。所以填完整的模型名也会禁止更长的同名模型：`gpt-4o` 同时禁止 `gpt-4o-mini`；
- 带 `*` 的规则要匹配整个名称，`*` 代表任意一串字符（可以为空，也可以包含 `/`）：`gpt-4*` 禁止 `gpt-4o`、`GPT-4-Turbo`，但不禁止 `chatgpt-4o-latest`；`*-thinking` 禁止 `claude-3-7-sonnet-thinking`；单独一个 `*` 禁止全部模型（编辑框会提示「将禁用全部模型」）。`?`、`[` 等其他字符都按字面匹配；
- 只有英文字母 A–Z 不区分大小写，其他字符（中文、带重音的字母等）按原样比较；
- 除了请求里的模型名，还会用去掉思考后缀（如 `-high`）和 `@` 修饰后的基础名再匹配一次，和令牌的模型限制认的名字一样；
- **不看渠道的模型映射**：如果你建过把系列名藏起来的别名（例如别名 `my-model` 映射到 claude 的模型），要把别名也加成规则；
- 编辑框下方显示「按当前规则会禁用 N 个模型」，可以展开看是哪些（按已启用的模型统计；没有「渠道管理：查看」权限的管理员看不到这一行，不影响保存）。

**分组规则：**

- 用户自己当前所在的分组总是可以用。如果之后他被改到（或被订阅套餐升降级到）一个列在禁止里的分组，这一条在他还在这个分组期间不生效，编辑框里这个分组旁边标着「当前所在分组，不生效」；
- 已经不存在的分组标着「分组已不存在」，可以删掉；
- 只要修改了使用限制再保存，服务器就会拒绝上面这两种分组，提示里写明是哪个分组（`分组 vip 不存在`，或 `分组 vip 是该用户所在的分组，不能禁止…`）。所以被订阅套餐移进禁止分组的用户，要先删掉这一条（或给他换个分组）才能保存其他规则的修改；只改用户名、备注等其他字段、不动使用限制时不受影响。

**用户那边看到什么：**

- `/v1/models`、令牌的模型选择、操练场的模型列表、模型广场（登录后）都不显示被禁止的模型；令牌分组选择、`/api/user/self/groups`、模型广场的分组里不显示被禁止的分组（也不显示成「锁定」）；令牌选 `auto` 时自动跳过被禁止的分组；
- 请求被禁止的模型返回 HTTP 403（错误码 `access_denied`）：`您的账号不能使用模型 claude-3-5-sonnet-20241022，如有需要请联系管理员。`（英文客户端是 `Your account is not allowed to use model … Contact the administrator if you need it.`）。令牌指定了渠道、令牌自己有模型限制、操练场、Responses WebSocket 都一样拒绝；
- 已有令牌绑定在被禁止的分组上：这个令牌的所有调用都返回 HTTP 403：`您的账号不能使用分组 vip，如有需要请联系管理员。`，查询以前用它提交的任务结果也一样被拒绝（和第八节充值门槛锁住的分组相同）。任务属于用户本人，可以换用他另一个没被禁止的分组上的令牌查询，或在控制台「任务日志」里查看；新建或编辑令牌时选这个分组会被拒绝，提示同样的话；
- 管理员用 `sk-密钥-渠道ID` 指定渠道时，如果这个渠道服务的分组全部被禁止，同样返回 403 和上面的分组提示（只要有一个分组没被禁止就放行）；
- 基于旧任务的视频 remix 按原任务的模型检查；模型规则不影响查询以前提交的任务结果（用没被禁止的分组上的令牌查询即可）。

**管理员也受限制：** 规则对所有角色生效。被限制的管理员在定价管理等读 `/api/pricing` 的页面里同样看不到被禁止的模型。限制只影响调用接口（中继），不影响控制台页面的使用。

**和第八节「分组充值门槛」的关系：** 两套规则互相独立，各自的设置互不影响。先查这里的禁止分组，再查充值门槛；被禁止的分组不会显示为「需累计充值」的锁定分组，充值或加白名单也不能解除禁止。

**生效时间：** 保存后下一个请求起在所有节点生效。有 Redis 时保存会立即刷新用户缓存；没有 Redis 时每个请求都读数据库。Responses WebSocket 从下一轮（下一个 `response.create`）开始生效；已经建立的 `/v1/realtime` 连接要等它断开，新连接才会被拒绝。

**数据异常时：** 这一项只由服务器校验后写入。如果数据库里的值被改坏（不是合法 JSON），这个用户按「禁止全部模型」处理，每次读取都在服务器日志里写一行错误（`用户 N 的使用限制不是有效的 JSON，管理员重新保存前禁止使用所有模型`），编辑框里显示一条 `*`。打开编辑框保存一次就会写回合法的值：保留 `*` 就是继续禁止全部模型，删掉 `*`（或改成需要的规则）就按新规则生效。

**接口（给脚本用）：** `GET /api/user/:id`、`GET /api/user/`、`GET /api/user/search` 的每个用户带 `access_restrictions: {"denied_groups": [...], "denied_models": [...]}`（存的原值，可能含用户当前的分组）。`PUT /api/user/` 带 `access_restrictions` 对象时整体替换（对象里缺少的数组按空处理），不带或为 `null` 时保留原值；两个数组都为空即清除限制。注意这个接口同时会用请求里的 `username`、`display_name`、`group`、`remark` 覆盖这些字段（缺少的按空值写入，分组变了还会让该用户的登录全部失效），所以脚本要先 `GET /api/user/:id`，把这四个字段的当前值原样带上，例如 `{"id": 12, "username": "alice", "display_name": "Alice", "group": "default", "remark": "", "access_restrictions": {"denied_groups": ["vip"], "denied_models": ["claude"]}}`。

**升级与回滚：**

- 启动时自动给 `users` 表加一列 `access_restrictions`（TEXT，可为空），不改已有数据；MySQL 5.7 加列时会重建一次 `users` 表，用户多时这次启动会慢一些；
- 用户缓存的格式变了，升级后各用户的缓存会从数据库重新加载一次；
- 回滚到上一个版本是安全的：旧版本不认识这一列，限制在回滚期间不生效，再升级后恢复。

## 三十、模型广场状态：5 分钟一根 + 立即检测

以前模型广场的状态条按小时一根，修好一个模型后要等下一个小时的柱子开始（平均半小时）才变绿；多节点时别的节点要等这一小时结束、下一次刷库后才看得到。现在：

**状态条怎么算：**

- 状态条画满整个时间范围（默认 6 小时，见下面的「时间范围」）：最左边是窗口开始，最右边是当前这一段（包含当前这几分钟），中间没有请求的时段默认画成绿色，可以改成灰色（见下面的「没有请求的时段用什么颜色」），有请求的按成功率着色（颜色和阈值不变）。鼠标移到柱子上显示起止时间和成功率，没有请求的绿色柱子显示「暂无异常」，灰色柱子显示「无请求」；
- 柱子的样子按站长给的截图：高 18 px、间隔 2 px、圆角 2 px，柱子平分整条宽度（没有固定宽度，左右顶满）。根数按条宽取最多的一档，保证每根加间隔至少 5.5 px：约 313 px 宽的状态条（例如站长截图里的系列卡片）36 根、每根 10 分钟；394 px 及以上 72 根、每根 5 分钟；手机和窄卡片 12–24 根（例如 106 px 时 18 根、每根 20 分钟）；变体行里固定 71 px 的小状态条 18 根。可选的根数是时段数的约数（6 小时 72 段时是 72、36、24、18、12），所以截图里的 55 根做不到，取 36。柱子按整段对齐（10 分钟一根时都从整 10 分钟开始），刷新时整根往左移，不会重新分组；
- 一根柱子合并了几个时段时，颜色和提示用这几个时段里**有请求的时段的成功率的简单平均**（每个有请求的时段算一次，不按请求数加权：公开接口故意不返回每个时段的请求数）。时段数不能被根数整除时，最老的不到一根的时段不画（例如 1 分钟桶、8 小时的 69 段在 313 px 上画 34 根、每根 14 分钟，最老的 1 段不画），但仍算在卡片上的百分比里；
- 卡片上的成功率、延迟、TPS 统计整个时间范围内的全部请求（按请求数加权，不是柱子的平均）。最近 N 小时没有请求的模型画一整条没有请求的颜色：默认的绿色下成功率的位置写「暂无异常」，延迟和吞吐两栏不显示；改成灰色后三个数字都显示「—」。两种情况都不编造 100%；有请求的点全落在没画的最老那一段时，也是一整条没有请求的颜色，加上百分比。怎么算成功见下面的「怎么算成功」；
- 汇总还没返回时，状态条显示灰色的加载占位（读屏读「加载中」），不再显示「—」和「暂无性能数据」，延迟和 TPS 仍显示「—」。成功率、延迟和吞吐一直留着常见数字的宽度，汇总回来时状态条不变窄、卡片不变高；例外是绿色时没有请求的模型，汇总回来后去掉延迟和吞吐两栏，状态条变宽。详情「性能」页第一次读取时显示加载动画，读取失败后保持「该模型暂无性能数据」。汇总请求失败时显示「—」，之后每 10 秒重试，成功前一直是「—」；
- 详情抽屉「性能」页每个分组的小状态条显示最近 24 小时：24 根、每根 1 小时（窄的手机上 12 根、每根 2 小时），同样取平均、没有请求的用同一个颜色设置，右边仍是这个分组的成功率；以前只显示放得下的最新 25–59 个 5 分钟点（2–5 小时）。可用率和延迟图、故障次数不变；
- 页面在前台时卡片和详情每分钟自动刷新一次，切到别的标签页一分钟以上再回来时卡片立即刷新，刷新时保留原来的柱子，不会闪成「—」。

**默认值和在哪改：** 系统设置 → 运维 → 模型性能指标：聚合时间桶默认「5 分钟」（另有 1 分钟、1 小时），刷库间隔默认 1 分钟。只有从没改过这两项的站点会用到新默认值；**以前在这里保存过「1 小时」或别的刷库间隔的站点保持原值，升级后请到这个页面看一眼**，需要时改成 5 分钟和 1 分钟。

**没有请求的时段用什么颜色（默认绿色）：** 同一页的开关「没有请求的时段显示灰色」（`perf_metrics_setting.idle_status_gray`），默认关闭，也就是绿色；打开后变成灰色（在浅色、深色和各个主题下都看得清的中灰）。卡片、变体行和详情抽屉的状态条一起变，有失败请求的时段照旧按成功率着色（90% 及以上浅绿，70% 到 90% 黄色，低于 70% 红色）。绿色时没有请求的地方不出现「无请求」和「—」：没有请求的柱子提示「暂无异常」，完全没有请求的模型在成功率的位置写「暂无异常」、不显示延迟和吞吐，详情「概览」页的三个数字换成一格「状态：最近 24 小时无异常」，「性能」页显示一条 24 小时的绿色状态条和「最近 24 小时无异常」，不再写「该模型暂无性能数据」；卡片上「状态」的提示写「没有失败的显示绿色」。「暂无异常」只表示没有记录到失败，不是测出来的结果，所以不写 100%；有真实请求后显示真实的成功率、延迟和吞吐；点过「立即检测」或渠道页「测试」后显示真实的成功率和延迟，吞吐仍是「—」（检测的回答太短，不记吞吐）。灰色时照旧写「无请求」和「—」。有请求的模型两种设置下数字都不变。保存它的节点马上生效（不进汇总缓存），其他节点在下一次从数据库同步设置时生效，开着的页面在下一次每分钟刷新时变。接口（`/api/perf-metrics/summary` 和 `/api/perf-metrics`）多返回 `idle_status_color`（`green` 或 `gray`）；「模型性能指标」关闭时不返回，因为那时没有样本不等于没有请求：没有数据的时段画灰色，没有数据的模型显示「—」，汇总请求失败时也一样。有几类调用从来不记样本：Midjourney、Realtime，以及提交时就失败的异步任务（视频等；提交成功的任务在结束时才记）。只有这类调用的模型也按「没有请求」显示（默认整条绿色，写「暂无异常」），即使这些调用失败了也一样，这时的绿色不代表调用成功，要看使用日志或错误日志。

**时间范围（默认 6 小时）：** 同一页的「状态条时间范围（小时）」，1–168 的整数，默认 6；保存超出范围或不是整数的值会被拒绝（提示「状态条时间范围必须是 1 到 168 之间的整数（小时）」），手动把数据库里的值改坏时按 6 小时算。窗口分成最多 72 个「时段」，每个时段是整数个时间桶，取能把 N 小时放进 72 段的最小值：5 分钟桶、6 小时是 5 分钟一段，正好 72 段；1 分钟桶、6 小时也是 5 分钟一段、72 段；5 分钟桶、24 小时 20 分钟一段；168 小时 140 分钟一段；1 小时桶、6 小时 6 段、168 小时 3 小时一段（56 段）。时段从 Unix 时间的整数倍开始，窗口是到当前这一段（包含当前时刻）为止的这么多段；不能整除时最多多出一段（1 分钟桶、8 小时是 7 分钟一段、69 段，多 3 分钟；5 分钟桶、29 小时 25 分钟一段、70 段，多 10 分钟）。以前 1 分钟桶或 N 大于 6 时只统计、只显示窗口里最新的 72 个时间桶，现在统计整个窗口，状态条也画满整个窗口；默认的 5 分钟桶、6 小时数字和以前完全一样。比时段更粗的旧行（例如以前的整点小时行）算进它开始时间所在的时段，开始时间在窗口里才算。只影响模型广场卡片（状态条、成功率、延迟、TPS）：详情抽屉仍是最近 24 小时，看板不变。汇总接口（`/api/perf-metrics/summary`、`/api/data/perf-metrics/summary`）多返回 `status_window_hours`（当前用的小时数）、`status_point_seconds`（时段长度，秒）和 `status_point_count`（时段数），客户端不能自己选窗口；汇总缓存按窗口分开，所以改了设置后保存它的节点马上生效，其他节点在下一次从数据库同步设置时生效（`SYNC_FREQUENCY`，默认 60 秒）。卡片上「状态」的提示写出当前的小时数、每根柱子的长度和时段长度，绿色时说明没有失败的显示绿色，灰色时说明灰色表示没有请求；最近 N 小时没有数据的模型也按服务器返回的值写。

**公开的汇总接口（模型广场）：** 页面打开时就请求一次汇总（和价格同时发出，不再等卡片画出来），不带模型名；服务器返回**所有模型**在状态窗口里的数字和状态序列，`hours` 参数不再影响结果（为了滚动升级时的旧节点仍发 `hours=6`），一次请求只有一条 SQL，由数据库按时段合并好，每个模型最多返回 72 行；同一组允许分组的访客共用同一份缓存（以前每页、每种排序和筛选的模型名不同，几乎从不共用），请求里换 `hours` 或模型名也不会让服务器重读。缓存从读完时起保留 30 秒；读一次超过 1.5 秒时（时间范围很长、桶很细、模型很多的站点）按读取耗时的 20 倍保留，最多 5 分钟，这样每组分组最多占数据库约二十分之一的时间（更慢的读取占得多一些），代价是新的请求最多晚 5 分钟出现在状态条上，这样的站点一根柱子通常是 20 分钟以上。本地用 150 个模型、2 个分组测过一次读取（MySQL 8.0 / PostgreSQL 16，约 13 MB 内存）：默认的 5 分钟桶、6 小时约 0.07 / 0.04 秒，5 分钟桶、24 小时约 0.2 / 0.2 秒，5 分钟桶、168 小时约 2.0 / 0.4 秒；1 分钟桶、168 小时（270 万行）MySQL 约 11 秒，这种组合建议改用 5 分钟桶。所有页、排序、筛选、搜索和系列视图都用这一份，翻页不再请求；浏览器里保留 30 分钟（以前 5 分钟），30 分钟内回到模型广场立即显示上次的状态条，过期了在后台刷新、不清空。还开着的旧页面照旧带模型名请求，从同一份汇总里取，仍然能用。MySQL 默认的排序规则不分大小写，只差大小写的两个模型名（例如 `Chat-Pro` 和 `chat-pro`）在 `perf_metrics` 里共用同一行，分不开：这两个模型显示同样的、合在一起的数字和状态条（SQLite、PostgreSQL 和区分大小写的列上各算各的）。没登录的访客遇到模型广场要求登录或已关闭时，汇总的 401 不再弹「会话已过期」，也不强制跳到登录页，由价格接口的回答决定去登录页（登录后回来）还是首页。看板的 `/api/data/perf-metrics/summary` 不变。

**数据库连接偶尔卡住时：** 程序通过公网连数据库时，个别连接会卡住几秒到几十秒，同时的其他查询正常（见第三十九节）。以前缓存过期后所有访客一起等这一次读取，重启后缓存是空的，更容易遇到；而且卡住的时间被当成「读取很慢」，这份汇总会保留最多 5 分钟，状态条看起来不刷新。现在有上一份汇总时最多等 2 秒，等不到就先用上一份（过期不超过 10 分钟），读完后换成新的；没有上一份时，3 秒没有结果就用另一条连接再读一次，先回来的算数，保留时间按这一次的耗时算。

**状态条为什么显示得慢、改了什么：** 不是首次打开提速（#60，已撤回）本身让状态条变慢，而是状态条的请求要带当前页的模型名，只能等价格返回、卡片画出来以后才发，于是每次打开、刷新、翻页、换排序都要多等一个往返（本地限速 150 ms 往返、5 Mbit/s 时约 0.2 秒，线上还要加上缓存未命中的查询，生产形状的数据上 0.4–0.67 秒），等待时状态条显示的「—」又和「暂无数据」一样；#60 让卡片早出现了约 0.6 秒，状态条就成了最后出现的东西。现在汇总和价格同时请求、不带模型名、翻页不再请求、浏览器保留 30 分钟，等待时显示加载占位。下表是本地同一份数据（40 个模型、7 天的 5 分钟数据）在撤回 #60 的版本（`ee3e320`）和这一版上的测量（Chromium、1440×900，从卡片出现到状态条出现柱子的间隔，毫秒；括号里是卡片 / 柱子出现的时间；前三行每种 9 次、两个版本交替测、取中位数，最后一行各 1 次）：

| 场景 | 撤回 #60 的版本（限速） | 这一版（限速） | 撤回 #60 的版本（不限速） | 这一版（不限速） |
|---|---|---|---|---|
| 第一次打开 | 258（2509 / 2799） | 0（2603 / 2624） | 175（844 / 1030） | 0（898 / 898） |
| 刷新 | 281（926 / 1219） | 0（1042 / 1042） | 127（543 / 669） | 0（547 / 547） |
| 翻到下一页 | 194（59 / 273） | 0（128 / 128） | 71（85 / 154） | 0（127 / 127） |
| 离开 5.5 分钟后回来 | 193（464 / 657） | 0（702 / 702） | — | — |

「限速」是 150 ms 往返、5 Mbit/s。测量时同一台机器上还有别的任务在跑，绝对时间偏大，看同一行的对比。柱子和卡片在同一次渲染里画出来，所以前三行里卡片本身晚 0–120 毫秒，柱子早 30–180 毫秒；最后一行的绝对时间只测了一次，不能比较快慢。限速时有几次价格比汇总先到，先显示加载占位，最多 250 毫秒后出现柱子；以前同样的时间里显示的是「—」（另一轮测量里，限速下第一次打开 9 次有 5 次这样，中位数 74 毫秒，以前是 206 毫秒）。离开 5.5 分钟后回来显示的是上次的状态条，后台刷新后原地更新。

**怎么算成功（宽松判定）：** 上游给了回答就算成功，没有回答或回答说明上游不能用才算失败，仅仅慢不算失败：

- 算成功：上游给出的任何回答——正常回答（再慢也算）；流式已经收到上游内容后被截断（没有结束标记就断开、`STREAMING_TIMEOUT` / `RELAY_TIMEOUT` 超时、连接中断、中间有一行解析不了）；长度上限等任何结束原因；内容拒绝（安全过滤、版权、提示词被拦截，流式和非流式一样）；上游拒绝请求本身：HTTP 400、405、409、413、415、422，以及 `invalid_request_error`、`context_length_exceeded`、Gemini 的 INVALID_ARGUMENT / FAILED_PRECONDITION（例如参数无效、上下文太长、所在地区不支持）、带 `invalid_request_error` 的 404；上游 200 但没有内容（`empty_response`），只限 Gemini 返回的确实是一个回答（带 `usageMetadata`、没有 `error`）；
- 算失败：没有回答——连不上、DNS/TLS 错误、连接被重置、在收到任何内容之前超时（包括本站的 `RELAY_TIMEOUT` / `STREAMING_TIMEOUT`）、有结束标记的协议（OpenAI 兼容的对话和 Responses、Claude、Gemini）的流一条数据都没有、也没有结束标记就断了（没有结束标记的协议，例如 xAI、Dify、百度的流和 OpenAI 的语音、图片流，没有数据而正常结束时和以前一样算成功）；上游 401、402、403、408、429、5xx（包括 504、524 这类网关超时），即使错误类型是 `invalid_request_error`（OpenAI 缺少密钥、密钥权限不够、账号停用都是这样返回的；只有错误码本身指明拒绝原因的除外，例如以 500 返回的 `context_length_exceeded`、以 403 返回的内容过滤）；密钥无效或余额不足——即使上游用 400 返回（错误码是密钥/权限/额度/限流类，或消息里有 "API key not valid"、"API key expired"、"Incorrect API key"、"Invalid API key"，或者有「自动禁用关键词」里的任何一个，例如 "Your credit balance is too low"；Gemini 的 OpenAI 兼容接口以 JSON 数组返回的错误也读其中的消息），否则一个已经不能用的渠道会显示成绿色；上游 200 却没有回答（`error` 对象或空对象，常见于代理；限经本站转换格式的请求，例如 Gemini 渠道接 OpenAI 格式或 Responses 客户端；原生 Gemini 客户端的非流式请求原样转发，和以前一样算成功）；模型不存在（`model_not_found`）；没有错误码的 404（多半是渠道地址填错了）；返回内容不可用（不是 JSON、200 里带 `server_error`）；上游在流里明确发来的错误事件按它的错误码和状态码判断（例如 Gemini 流里的 503 算失败，`invalid_request_error` 算成功；上游是另一个 new-api 时，它发来的 `new_api_error` 错误事件也这样判断，不当成本站自己的错误）；
- 不计入：本站自己的拒绝（参数校验、用户额度不足、敏感词、内容审查）和客户端中途取消，和以前一样；
- 重试：一个用户请求只记一次，按最终结果（先失败、换渠道后成功只记一次成功）；重试时找不到可用渠道或密钥（`get_channel_failed`、`channel:no_available_key`、`channel_quota_exhausted`）时按上一次尝试的上游回答判断，没有上一次尝试就不计；
- 上游的状态码先按渠道的「状态码映射」换算再判断（不变）。平均延迟现在也包含被上游拒绝的请求（它们一般很快，平均延迟会略低）；TTFT 和 TPS 不受影响。只改模型广场的统计：计费、重试、渠道自动禁用、日志和返回给客户端的内容都不变（例如被截断的流仍然在末尾收到「上游在回答完成前断开」的错误事件）；
- OpenAI 兼容的对话流里夹带的 `{"error": …}`，1.0 起按里面的错误类型判断，以前一律算成功；
- 已知限制：渠道测试开着「流式」（Codex 渠道或手动选择）时，流输出后没有结束标记，测试本身判为失败，状态也记失败（不变，改它会改变测试结果和自动禁用）。

**存储：** 5 分钟一桶的行数大约是按小时的 12 倍（每个有请求的模型 × 分组每 5 分钟一行）。保留天数为 0（永久保留）时设置页会提示，建议设成 30 天左右。

**写库频率：** 每个节点每次刷库（默认每分钟）把内存里所有分桶的计数累加写入数据库，当前这一根也写；一个有请求的「模型 × 分组」每分钟最多一次写入，没有请求的不写。重启最多丢失约 1 分钟的样本（以前是当前这一小时）。

**多节点：** 每个节点每个刷库间隔写一次库，汇总接口在每个节点有 30 秒内存缓存（读取很慢的站点更久，最多 5 分钟，见上面的「公开的汇总接口」），所以别的节点上的新请求最迟约「刷库间隔 + 30 秒」后在任何节点可见。「立即检测」和渠道页「测试」的样本也一样先只在执行它的那个节点的内存里：执行节点清空自己的缓存，自己马上（渠道页的测试最多 5 秒）可见；其他节点要等执行节点下一次刷库（最多一个刷库间隔，默认 1 分钟）再加上自己的缓存过期（最多 30 秒）才看得到。负载均衡把检测后的刷新请求分到别的节点时，状态条要到那之后的下一次自动刷新（每分钟一次）才变。

**立即检测：**

- 谁能用：有「渠道管理：运维渠道」权限的管理员（root 和默认的管理员都有），在模型详情「性能」页最上方点「立即检测」。普通用户看不到；
- 做什么：对这个模型的每个已启用渠道（只算这个模型的能力已启用的渠道，按优先级从高到低、再按 ID，最多 10 个，其余显示为「未检测的渠道」）各发一次真实请求（同时最多 3 个，按这个顺序开始，所以到时限没测到的总是排在最后的渠道），和渠道页对这个模型、端点选「自动」时点「测试」完全一样：同样的请求内容和端点判断、同样计费、同样写一条「模型测试」消费日志。每个渠道的结果（成功/失败、耗时、错误信息）显示在按钮下方，结果计入状态条，页面立即刷新。**1.0 起，任务插件提供的生图模型会真的生成一张图，上游会收费**（本站不扣用户的钱）；视频等不能马上出结果的任务模型显示「任务接口的渠道测试仅支持同步图片生成」，不计入状态；
- 不改渠道状态：失败不会禁用渠道，成功也不会启用已禁用的渠道，也不更新渠道的响应时间；
- 时间限制：整次检测最多 50 秒（赶在 nginx 默认 60 秒超时之前返回），到时还没结束的渠道显示「超时」，不计入状态；已经测完、但到时还没写进状态的渠道（例如数据库很慢）照常显示结果，标为未计入，之后也不再计入；关掉页面不会中断已经开始的测试；
- 同一个模型 10 秒内不能再检测（每个节点各自计算），提示「这个模型刚检测过，请几秒后再试」；同时点击的请求共用一次检测；
- 端点：和渠道页的「自动」一样按模型名判断，只能出图的模型（任务插件提供的除外，见上）会按对话请求测试，可能失败；全局设置让这个渠道的对话走 Responses 接口时，1.0 起测试也走 Responses；判断规则和用户请求相同（见上面的「怎么算成功」）：上游返回 400 一类拒绝时计为成功（按钮下方的检测结果把这个渠道标为「已回答（上游拒绝）」、算进成功数，并照常显示上游的消息；连到还没升级的节点时仍显示「失败」），密钥/额度/限流、5xx、连不上、返回内容不可用计为失败；和用户请求一样，上游的状态码先按渠道的「状态码映射」换算再判断（例如把 400 映射成 503 的渠道，上游 400 计为失败；把 500 映射成 400 的渠道，上游 500 计为成功；连不上上游时不换算）；
- 服务器日志每次检测写一行：`用户 1 检测模型 "gpt-4o"：测试 2 个渠道，成功 2 个，计入状态 2 个，跳过 0 个`。

**渠道测试也计入状态：** 渠道页的「测试」和定期渠道测试（「定期渠道测试」开启时）现在也算状态样本，只记耗时和成功与否（判断规则和「立即检测」相同），按渠道里这个模型已启用的分组各记一次（同时能用几个这些分组的用户会在每个分组各看到一次）。渠道页的「测试」计入后，执行它的节点马上清空汇总缓存；但同一个节点 5 秒内最多清空一次，5 秒内的其余测试（例如「批量测试模型」一秒好几个）在这 5 秒结束时一起清空一次，免得批量测试期间每个访客都要重新查询汇总。定期渠道测试不清空缓存，等它自然过期（30 秒）。只算测试时已启用的渠道：自动禁用的渠道被定期测试时不计入（「主动检查全部渠道」也会测它们，但不计；渠道测试模式选「仅检查被自动禁用的渠道」时只测这些渠道，所以什么也不计）。开着定期测试就等于在用自己的额度做主动监控；渠道的第一个模型不能用对话请求测试时（例如只能出图），请在渠道里设一个能对话的「测试模型」，否则它的测试失败现在会公开显示在那个模型的状态条上。NovelAI 渠道的测试只读账号信息，不计入。绑定任务插件的渠道，定期测试不会替它提交任务，跳过、不计入。

**升级（没有请求默认绿色这一版）：** 没有数据库结构变化。升级后没有请求的时段从灰色变成绿色，想保持灰色就打开上面的开关。滚动升级期间旧节点不返回颜色，由它回答的那一次仍画灰色和「—」。回滚是安全的：库里多出的 `perf_metrics_setting.idle_status_gray` 一行被忽略，恢复为灰色。

**升级（状态条拉满这一版）：** 没有数据库结构变化。默认的 5 分钟桶、6 小时数字不变；用 1 分钟桶或时间范围大于 6 小时的站点，卡片上的成功率、延迟、TPS 改为统计整个窗口（以前只统计最新的 72 个时间桶），数字可能和以前不同。还开着的旧页面照旧带模型名请求，仍然能用；新页面连到还没升级的节点时，用 `bucket_seconds` 和 `status_window_hours` 自己算出时段；旧节点不带模型名时按 `hours=6` 从整点算起，只返回最近 5–6 小时的数据（1 分钟桶时只有最新的 72 个时间桶），所以滚动升级期间状态条更早的部分显示为灰色：默认设置下是最老的不到一小时，时间范围大于 6 小时的站点会灰一大段，所有节点升级完就恢复。

**升级（时间范围和宽松判定那一版）：** 没有数据库结构变化。时间范围默认 6 小时：请求稀疏的模型会少显示柱子，不再显示几天前的数据，最近 6 小时没有请求的模型不画柱子、只显示「—」；新的成功判定只影响升级后记下的样本，升级前已记成失败的（例如被截断的流）不会改写，会在 6 小时内移出窗口。以前的整点小时行在状态条上各占一根，开始时间在时间范围内才显示；鼠标提示按当前的时间桶大小写起止时间，旧的小时柱子也写成 5 分钟，属已知现象。汇总接口的返回大约变成原来的 3 倍（每个序列最多 72 个点，原来 24 个；有 gzip）。

**回滚：** 回滚「状态条拉满」这一版是安全的：旧页面带模型名请求、读 `models[]`，新服务器照样回答；新服务器多返回的几个字段旧页面不读；浏览器里还开着的新页面连到旧服务器时，按 `bucket_seconds` 和 `status_window_hours` 自己算时段，旧服务器的 `models[]` 也带每个模型的序列，状态条照常显示（旧服务器只返回最近 5–6 小时、1 分钟桶时最新的 72 个时间桶，更早的部分显示为灰色，刷新页面后换成旧页面就恢复）。只回滚时间范围和宽松判定（回到「5 分钟一根 + 立即检测」的那一版）是安全的：那一版回到「最远看 7 天」和严格的判定，数据库里多出的 `perf_metrics_setting.status_window_hours` 一行被忽略；按新判定记下的样本（例如上游 400 记成功）留在库里，直到移出它的窗口。再往前回滚到按小时一根的版本也是安全的：旧版本的卡片状态条照样把 5 分钟的行按小时合并显示，「立即检测」的接口随之消失，渠道测试也不再计入状态。但旧版本的详情抽屉不合并：最近 24 小时里已存下的 5 分钟行会一行一个点（每个分组最多 288 个），分组的小状态条会超出表格单元格，可用率和延迟图的标签只有整点，直到这些行移出 24 小时窗口；介意的话先在设置页改回「1 小时」，等一天再回滚。没保存过聚合时间桶的站点回滚后自动恢复按小时存；保存过「5 分钟」的站点想按小时存，要把它改回「1 小时」。

---

## 三十一、充值活动（充 A 得 B、限时首充折扣、某档首充折扣）

**是什么：** 在一段时间内给在线充值加优惠：「充 A 得 B」（例如充 10 得 11、充 50 得 55），或者打折（例如 8 折）。每个优惠可以设成「每人限一次」「新用户专享」。可以同时开多个活动；最多 20 个活动，每个活动最多 20 个优惠。

**在哪设置：** 系统设置 →「计费与支付」→「充值活动」（在「支付网关」下面）。权限和支付网关相同：默认只有 root 能看、能改；root 在某个管理员的权限表里勾上「支付网关」后，那个管理员也能用；副管理员不能。新增、编辑、删除活动后要点「保存活动」才会生效（保存的是整份列表，服务器给新的活动和优惠分配 id），多节点部署时其它节点最多晚 `SYNC_FREQUENCY` 秒（默认 60 秒）。

**活动的设置项：**

| 项 | 含义 |
|---|---|
| 活动名称 | 1–64 个字符，用户会在钱包页、确认框、账单记录和充值日志里看到 |
| 启用 | 关闭后活动保留，但不提供任何优惠 |
| 开始时间 / 结束时间 | 都可以不填（不限）。从开始时刻起生效，到结束时刻失效（结束那一刻已经不算）；是否进行中按服务器时钟判断，列表里的「未开始 / 进行中 / 已结束 / 已关闭」按浏览器时钟显示。**按浏览器所在的时区填写**：对话框里两个时间下方写着这个时区（例如 `Asia/Shanghai (UTC+08:00)`），活动列表和用户钱包页的时间后面也带 UTC 偏移。电脑时区是 UTC 时给中国用户设「12 月 12 日 0 点」，实际是北京时间 8 点，请先看清时区 |
| 优惠（1–20 个） | 见下表 |

| 优惠的设置项 | 含义 |
|---|---|
| 类型 | 「赠送」：按原价付款，到账 = 充值数量 + 赠送；「折扣」：付「原价 × 折扣率」，到账和原价一样 |
| 最低金额（折扣）/ 充值（赠送） | 同一个门槛：折扣优惠的这一栏叫「最低金额」，赠送优惠的叫「充值」（「充 A 得 B」里的 A）。整数，≥ 1。充值数量 ≥ 它就能用（是门槛，不是只限这一档） |
| 最高金额 | `0` = 不限；和最低金额相同 = 只限这一档 |
| 到账（赠送） | 「充 A 得 B」里的 B，必须大于「充值」A，最多 2 位小数。保存的是赠送 B − A：固定数量，不随充值数量变大，也不乘充值分组倍率。赠送换算成额度（货币显示时 × `QuotaPerUnit`，Tokens 显示时按 token 四舍五入）后必须在 1 到 9,007,199,254,740,991 之间，对话框里就会提示，例如 Tokens 显示时「充 1000 得 1000.4」的赠送只有 0.4 个 token，会被拒绝 |
| 折扣率（折扣） | 用户实际支付的比例，大于 0、小于 1，最多 4 位小数：`0.8` = 8 折 |
| 每人限一次 | 每个用户只能用到一次；以前充值过的用户也能用这一次 |
| 新用户专享 | 只给从没有成功充值过的用户。易支付、Stripe、Creem、Waffo、Waffo Pancake 的订单和管理员补单都算充值过；订阅套餐、兑换码、后台加额度、签到和邀请奖励不算 |

**金额的单位：** 最低金额（赠送优惠里叫「充值」）、最高金额和「得 B」的 B，与「支付网关」里的「充值金额选项」「充值金额折扣」是同一个单位，也就是用户在钱包里填的「充值数量」：额度显示方式为美元、人民币或自定义货币时，1 = 1 个单位的额度（`QuotaPerUnit`，默认 500000，也就是 $1 的额度）；显示方式为 Tokens 时，1 = 1 token。**人民币显示时它不是元**：钱包把档位显示为「充值数量 × 汇率」，实际收款是「充值数量 × 充值价格」。按「充值金额选项」里的数字来设门槛即可，例如选项是 10、50、100、500，门槛就填 10、50、100、500。

**示例：**

1. **充 10 得 11**（充值数量 ≥ 10 都送 1）：新建活动，填名称和起止时间，添加优惠：类型「赠送」、充值 `10`、最高金额 `0`、到账 `11`，保存活动。
2. **充 50 得 55、充 100 得 110、充 500 得 575**：在同一个活动里加三个赠送优惠（充值 `50` / `100` / `500`，到账 `55` / `110` / `575`）。按门槛匹配，只取最划算的一个：充 60 送 5，充 150 送 10，充 500 送 75。
3. **首充 8 折**：添加折扣优惠，最低金额 `1`、最高金额 `0`、折扣率 `0.8`，再按想要的「首充」选开关：
   - 打开「新用户专享」：只有从没充值成功过的用户的第一笔打 8 折；
   - 打开「每人限一次」：活动期间每个用户的第一笔打 8 折，以前充值过的用户也有一次。
4. **某档首充折扣**（例如 100 这一档每人第一次 8 折，用过就没有了）：添加折扣优惠，最低金额 `100`、最高金额 `100`、折扣率 `0.8`，打开「每人限一次」。用过之后再充 100 按原价（或其它适用的优惠）。

**一笔充值只用一个优惠，选对用户最划算的：** 所有进行中、符合条件的活动优惠，加上「充值金额折扣」里这个金额的永久折扣（只在 0 < 折扣 < 1 时参与），比较「对用户值多少」，只用最大的一个，不叠加：

- 值多少（按充值数量的单位，精确小数比较）：赠送 = 赠送的数量；折扣 = 充值数量 × (1 − 折扣率)；永久折扣 = 充值数量 × (1 − 折扣)。
- 一样多时：不带限制的优先（不把「每人限一次」「新用户专享」浪费在打平上），然后活动优惠优先于永久折扣，然后按活动在列表里的顺序、优惠在活动里的顺序。
- 例：「充值金额折扣」里 100 是 `0.88`（省 12），活动里有「充 100 得 112」（送 12）：打平，用活动的赠送。300 是 `0.9`（省 30），活动里有「充 300 得 330、每人限一次」：打平，用永久折扣，限一次的优惠留着。
- 永久折扣胜出、或者没有可用的活动优惠时，价格和以前完全一样。

**用户看到什么：**

- 钱包页：每个进行中的活动一条横幅（名称、结束时间及其 UTC 偏移、优惠）；每个预设档位标出会用到的优惠（「送 X」或「X 折」，没有活动优惠时照旧显示永久折扣）；横幅里用过的「每人限一次」优惠标「已使用」并变灰，「新用户专享」的优惠对老用户变灰。
- 用户切回钱包页（例如在新标签页付完款回来）或页面上最早结束的活动到点时，钱包页重新读取活动和用户的使用情况并重新报价，不用手动刷新。
- 选好金额后：报价和支付确认框显示实付、到账、其中赠送和活动名称；用了活动折扣时显示原价并划掉，不再显示永久折扣。
- 账单记录（用户自己的和管理员看的同一个对话框）：订单带活动名、优惠和状态（已生效 / 未生效：已使用过 / 未生效：非新用户；还没付款的订单显示「支付后确认」）。
- 充值日志：原来那一句后面多一段，例如「活动「双十二」：含赠送 …」「活动「首充」：8 折」，没生效时写明原因。

**哪些支付方式：**

- 易支付、Stripe、Waffo、Waffo Pancake：折扣和赠送都用，报价就是实际收款金额。
- Stripe 从 1.0 起才有折扣，以前只用赠送。没有折扣、没有分组充值倍率时，按 Stripe 价格 × 数量收款；有的时候，按「Stripe 网关」里的「单价」现算出金额再收。这个单价必须和 Stripe 价格的金额一致，否则下单失败（见第五十二节）。
- 不参与：Creem（固定商品）、订阅套餐（任何支付方式）、兑换码、后台加减额度、用余额购买、签到和邀请奖励。
- 低于某个支付方式最低充值的金额照旧被拒绝，不因活动放宽。

**下单、未付款的订单和并发：**

- 下单时服务器重新选一次优惠（不信任页面上显示的），把选中的优惠记在订单上（活动名、优惠、折扣率或赠送额度、限制）。之后几分钟内（默认 5 分钟）改活动、关活动、删活动都不影响这张订单。**超过这个时间才付款，按付款时的价格和活动重新算**，活动已经结束的就没有优惠了，见第五十四节。
- 到账时再查一次：「每人限一次」的优惠已经在这个用户的另一笔成功订单上用过，或者「新用户专享」的用户已经有了另一笔成功充值，这笔订单的优惠**不生效**：赠送不发，只到账充值数量；折扣订单按实付的钱在原价下能买到的额度到账（充值数量对应的额度 × 折扣率，向下取整，至少 1），折扣不会给第二次。充值日志写明未生效和原因，账单记录显示「未生效」。
- 并发：付款前对同一个「每人限一次」优惠下了两笔单，两笔都显示有优惠；先到账的那笔生效，后到账的那笔按上一条处理。到账时先锁订单再锁用户，多个节点同时收到回调也只会生效一次。
- 管理员在充值记录里「补单」时，和支付回调一样检查「每人限一次」和「新用户专享」，但不按付款太晚处理：价格和优惠都以下单时为准。
- 赠送额度和充值数量一起受钱包上限约束：报价和下单前的检查已经算上赠送，超出上限的会被拒绝。

**累计充值不含赠送：** 分组准入（第八节）、签到的付费用户和邀请奖励门槛（第十六节）、邀请防刷里「充值过」的判断，都只按订单的充值数量或支付金额算，赠送的额度不计入；折扣订单按充值数量计入。

**修改与重跑：** 编辑活动会保留活动和优惠的 id，已经用过「每人限一次」优惠的用户仍然算用过。想让所有人再用一次，请新建一个活动，不要改旧活动。删除活动不会删掉订单上的记录。

**多节点：** 设置最多 `SYNC_FREQUENCY` 秒后同步到其它节点，这期间一个节点上的报价可能和另一个节点下的单不同；收款和到账以下单的节点选中、记在订单上的优惠为准（超过保留时间才付款的除外，见第五十四节）。

**检查：**

- 充值信息 `GET /api/user/topup/info`：已确认支付合规且有进行中的活动时多返回 `promotions`，每个优惠带 `user_status`（`available` / `used` / `not_new`）；否则响应和以前一样。
- 四个报价接口 `POST /api/user/amount`、`/api/user/stripe/amount`、`/api/user/waffo/amount`、`/api/user/waffo-pancake/amount`：用了活动优惠时多返回 `promotion`（活动、优惠、`bonus_quota`、原价 `regular_money`），`data` 仍是实付金额；没用活动优惠时和以前一样。
- 服务器日志（`DEFAULT_LANGUAGE=zh-CN`）：`充值活动已生效 trade_no=… user_id=… offer_id=… kind=… bonus_quota=…`、`充值活动未生效 trade_no=… reason=forfeited_used`（或 `forfeited_not_new`、`forfeited_late`）。
- 数据库 `top_ups.promotion_status`：`pending`（还没到账）、`applied`、`forfeited_used`、`forfeited_not_new`、`forfeited_late`（付款太晚，第五十四节）；没有活动的订单为空。

**升级：** `top_ups` 表加 9 列（`promotion_activity_id`、`promotion_offer_id`、`promotion_name`、`promotion_kind`、`promotion_rate_bp`、`promotion_bonus_quota`、`promotion_once_per_user`、`promotion_new_users_only`、`promotion_status`），都是 NOT NULL 带默认值，启动时自动加：MySQL / PostgreSQL 用一条 `ALTER TABLE` 加齐（MySQL 5.7、PostgreSQL 10 及以下会因此重写一次 `top_ups` 表，表很大时这次启动慢一些），SQLite 由 AutoMigrate 加；第二次启动不再改表。照常先备份数据库。新设置项 `payment_setting.topup_promotions` 默认 `[]`：没有配置活动时，价格、报价、充值信息和到账都和以前一样，也不多查数据库。

**回滚：** 旧版本不认识新列和 `payment_setting.topup_promotions`（选项表里多一行，不影响）。回滚前最好先关掉所有活动，并等用了活动的未付款订单付完或作废：回滚后旧版本把它们当普通订单——赠送订单只到账充值数量（不发赠送），折扣订单按充值数量到账（折扣照给，不再检查「每人限一次」「新用户专享」）。这些订单的 `promotion_status` 停在 `pending`，以后再升级回来也不算「用过」。

---

## 三十二、使用日志：「工具调用」和「生成标题」等标记（一次提问多条扣费，不是重复扣费）

**为什么：** 带工具的客户端（编程助手、能搜索或接了 MCP 的聊天软件）每轮都要发一次请求：模型说要用某个工具，客户端执行，再把结果当成一次新的请求发回，直到模型给出最终回答。用户只问了一次，日志里却有很多条、每条都扣费，容易以为是多扣费。

**用户看到什么：**

- 使用日志的「时间」列，「消耗」旁边多一个浅蓝色标记「工具调用 · 第 2 次」（手机端在卡片的「消耗」旁边）。鼠标停在上面显示「同一次提问的第 2 次请求」。标记太长时换到下一行，不加宽表格。
- 点开详情，「工具调用」一节说明为什么一次提问可能有多条记录，并列出：本次请求是同一次提问的第几次、带回了几个工具结果、模型要求调用几个工具。
- 导出的 CSV 的「详情」列也带上这个标记。

一次提问用了两轮工具时，三条记录是这样的：

| 记录 | `other.tool_use` | 意思 |
|---|---|---|
| 第 1 次 | `{"calls":1,"step":1}` | 用户提问，模型要求调用 1 个工具 |
| 第 2 次 | `{"calls":2,"results":1,"step":2}` | 客户端带回 1 个结果，模型又要求调用 2 个 |
| 第 3 次 | `{"results":2,"step":3}` | 客户端带回 2 个结果，模型给出最终回答 |

**有人说多扣费时怎么查：** 按用户和时间看日志。

- 连续的「第 1 次、第 2 次、第 3 次……」就是同一次提问里的多次请求。每次请求都要把前面的内容再发一遍，所以输入通常一次比一次多。Claude 渠道用了缓存时，前面的内容记在「缓存读取」和「缓存写入」里，「输入 Token」可能只有几个，要把它们加起来看。
- 出现两条相同的「第 N 次」：客户端把同一轮请求又发了一次（超时或断线后自动重试、用户点了重试），或者同时跑着几个对话或子任务。请求 ID 不同就是两次真实的请求，各自计费。
- 每次聊天前都多出一条输入很少的记录（例如输入 22，后面那条输入几万）：多半是客户端的「向量记忆」，把用户这句话发给了填在那里的聊天模型。现在会直接拒绝、不收费，见第五十三节。
- 没有标记的记录是普通请求，或属于下面「看不出来」的情况。

**说明：**

- 「第几次」是从客户端发来的对话里数的：从最后一条用户提问往后，每带回一轮工具结果加一次。同一轮并行的几个结果算一轮。紧跟在工具结果后面的用户消息算这一轮的一部分，不算新的提问：很多客户端把图片、提醒单独放在这样一条消息里。网关换渠道重试、流式和非流式不影响这个数字。
- 只有「工具调用」、没有次数：请求里没有用户提问，网关数不出来，例如 Responses 用 `previous_response_id` 接着上一次回答，或历史被压缩过。
- 上游自己在一次请求里执行的工具（网页搜索、文件搜索、代码执行、图片生成、远程 MCP、Gemini 的 Google 搜索、xAI 的 X 搜索）不算，它们不会产生新的请求；要另外收费的照旧由「费用」旁边的标记显示。
- `tool_use` 只存三个数字，工具名、参数和结果都不进日志。它对用户、管理员和 root 都可见，只有消费记录才有。
- 计费、Token 数、工具附加费、重试、模型状态和客户端收到的内容都不变。没有数据库结构变化，没有新设置，不影响没有用到工具的请求。

**看不出来的情况：**

- 升级前的记录没有这个标记，也不会补上。
- 客户端把工具结果写成普通的用户消息（例如用 XML 文字描述工具的旧客户端），这种请求会被当成新的提问。
- 用户在工具执行途中追加的话，或在模型回答之前中断、接着问的新问题，前面紧挨着工具结果，仍算同一次提问，次数接着往上加。
- 客户端自己删减或总结了历史时，次数从留下来的那条用户消息开始数，会偏小。
- 只用强制工具来拿结构化输出、不带回结果的客户端，每条都是「第 1 次」。
- 不支持返回工具调用的渠道（AWS Nova、Cohere、腾讯、讯飞、智谱 v3、百度 v1、PaLM、Dify、Coze），回答里本来就没有工具调用；请求带回工具结果时仍会显示。
- 实时语音（Realtime）会话和 `/v1/responses/compact`（压缩历史）不标记。

### 客户端自己发的请求：「生成标题」「生成标签」「推荐追问」「压缩历史」

**为什么：** 很多聊天软件会用用户的密钥在后台多发几次请求：给新对话起标题、打标签，回答之后推荐下一个问题，对话太长时压缩历史。用户只问了一次，日志里却有两条或更多。这类记录现在在「消耗」旁边有一个浅紫色标记，点开详情有一段说明，CSV 的「详情」列也带上它。

| 标记 | `other.client_task` | 意思 |
|---|---|---|
| 生成标题 | `title` | 客户端请模型给对话起标题。有的客户端在新对话里发一次，有的每条消息都发，用户点「重新生成标题」时也是它 |
| 生成标签 | `tags` | 客户端请模型给对话打标签 |
| 推荐追问 | `follow_up` | 客户端请模型推荐接下来可以问什么，有的客户端每次回答之后都发 |
| 压缩历史 | `summary` | 客户端请模型把前面的对话压缩成摘要，自动触发或用户自己点了压缩 |

**能认出哪些客户端：** 按各客户端源码里固定的提示词认，只看提示词该出现的位置（系统提示词的开头，或最后一条消息的开头和结尾）。

- 标题：Cherry Studio（桌面版和手机版，1.4.4 起自己改了提示词也能认出）、NextChat、LobeHub / LobeChat、Open WebUI、Chatbox、RikkaHub、Kelivo、LibreChat、Dify、FastGPT、big-AGI、Page Assist、Jan、DeepChat、AIaW、Operit、TypingMind、Claude Code、Codex CLI、opencode、Kilo Code、Gemini CLI、Qwen Code、Continue、Zed、Goose、Crush、VS Code Copilot Chat（自己指定了小模型时）。
- 标签：Open WebUI。
- 推荐追问：Open WebUI、RikkaHub、Kelivo、Dify、FastGPT、Claude Code、Qwen Code、Cherry Studio 2 的智能体、LobeHub。
- 压缩历史：NextChat、Open WebUI、LobeHub / LobeChat、Chatbox、Cherry Studio 2、RikkaHub、Kelivo（1.2 起，1.3.5 起自己改了提示词也能认出）、LibreChat、AnythingLLM、FastGPT、Claude Code（离开一会儿再回来时的简短回顾也算）、Codex CLI、opencode 2、Gemini CLI、Qwen Code、Operit。

**认不出来的情况（没有标记，照常计费）：**

- 用户或管理员改过提示词，或客户端新版本换了提示词。Open WebUI、LibreChat、RikkaHub、Kelivo、TypingMind、Page Assist、opencode、Crush、Dify、FastGPT 都可以改。
- 闭源、提示词不公开的客户端（Msty、ChatWise、OpenCat、BotGem，Codex 的桌面版和 VS Code 扩展）；Cherry Studio 1.4.3 及更早版本的希腊语、西班牙语、法语、葡萄牙语、俄语界面。
- 还没有收录的压缩请求：opencode 1.x、Cherry Studio 手机版、DeepChat、Jan、Zed、Crush、TypingMind 等。
- 其他后台请求：改写搜索词、输入补全、整理记忆、选表情，以及 `/v1/responses/compact`。
- 升级前的记录。AnythingLLM、Cline、Roo Code、GPT Mobile 的标题在本地生成，本来就没有请求。

反过来，把客户端的提示词贴在消息最前面发给模型的人，也可能看到标记：有些提示词没有固定的结尾，后面再加一句自己的问题，照样会被认成客户端发的。自己的助手的系统提示词以某个客户端的提示词开头时也一样。压缩历史的规则大多要求前面已经有对话，所以新对话的第一条消息就贴这类提示词不会被标上。

**用户不想要这些请求时，让他在客户端里关：**（下表的开关和默认值来自客户端源码，菜单位置以用户手里的版本为准。没有特别写明的都只说标题；这些客户端的推荐追问和压缩历史怎么关，没有查到）

| 客户端 | 什么时候发 | 怎么关 | 换便宜的模型 |
|---|---|---|---|
| Cherry Studio | 第一次回答之后，一个对话一次，默认开 | 「快速模型设置」里的「对话自动重命名」（1.x 叫「话题自动重命名」） | 「快速模型」 |
| NextChat | 对话有一定长度后发一次，默认开；摘要在没总结过的历史超过一定长度时反复发 | 「自动生成标题」；摘要是「历史摘要」 | 「对话摘要模型」 |
| LobeHub / LobeChat | 话题的第一条消息之后（旧版是保存话题时） | 源码里没找到开关 | 「系统任务」里的「话题自动命名」 |
| Open WebUI | 标题和标签一个对话各一次，追问每次回答之后都发，默认都开 | 用户：「自动生成标题」「自动生成对话标签」「自动生成追问」；管理员：「标题生成」「追问生成」 | 管理员：「系统模型」（旧版叫「任务模型」） |
| Chatbox | 新对话有内容后约 1 秒，一次，默认开 | 「自动生成聊天标题」 | 「默认话题命名模型」 |
| RikkaHub | 标题在第一次回答之后，建议在每次回答之后，默认都开 | 「自动生成对话标题」「启用聊天建议」 | 「快速模型」 |
| Kelivo | 标题在第一条消息或第一次回答之后，默认开；建议默认关 | 「标题总结模型」处的开关 | 「标题总结模型」 |
| Jan | 第 1 次回答之后，以后每 4 次回答再发一次，默认开 | 「自动生成对话标题」 | 不能换，用对话的模型 |
| LibreChat | 一个对话一次 | 只有管理员能关 | 管理员：`titleModel` |
| Dify | 新对话开始后约 1 秒 | API 调用方传 `auto_generate_name: false` | 工作空间的默认系统模型 |
| Claude Code | 第一条消息之后，新版本之后还可能更新；2.1.70 及更早版本每条消息都发 | 环境变量 `CLAUDE_CODE_DISABLE_TERMINAL_TITLE=1` | 环境变量 `ANTHROPIC_DEFAULT_HAIKU_MODEL` |
| Codex CLI | 第一条消息之后 | 源码里没找到开关 | 接网关时用当前模型 |
| opencode | 第一条消息之后 | 停用 title 智能体 | `small_model`（v1）或 title 智能体的模型 |
| Zed | 第一轮，带上整段对话 | `agent.auto_generate_thread_titles: false` | `agent.thread_summary_model` |
| Qwen Code | 设置了快速模型时，回答之后 | 环境变量 `QWEN_DISABLE_AUTO_TITLE=1` | 快速模型 |
| Continue | 第一次回答之后 | `disableSessionTitles` | 不能换 |

**说明：**

- 日志只存种类，不存提示词、对话内容和客户端名称，对用户、管理员和 root 都可见，只有消费记录才有。网关不拦截、不修改、不打折，计费、Token、重试和模型状态都不变。
- 有 `client_task` 的记录不再写 `tool_use`：用强制工具拿标题的请求、接在工具调用后面的压缩请求，都不是同一次提问的下一轮。
- 识别用的是客户端发来的原始请求，在渠道转换和加上渠道系统提示词之前。请求插件的 `ingress` 阶段如果把文字加进了同一段系统提示词的前面，就认不出来。
- 每次请求只比较很短的几段文字，耗时不随对话变长而增加。

**怎么加一条规则：** 客户端的提示词变了，或要支持新的客户端时，改 `relay/common/client_task_rules.go`。从客户端源码里找到提示词，在对应种类下加一项：客户端和版本（`client`）、种类（`kind`）、位置（`in`）、开头的固定文字（`texts`，几个版本或语言写几条），再加上能加的限制（`end` 结尾、`contains`、`nearEnd`、`firstExchange` 只认新对话、`afterMessages` 只认接在对话后面的）。旧文字不要删，还有人用旧版本。人平时会说的短句（例如「给对话起个标题」）不要加。`go test ./relay/common -run ClientTask` 会自动用新规则在四种请求格式里各跑一遍，并确认前面多了字就不认；写了 `end` 的，后面多了字也不认。只收公开客户端的提示词。

**升级与回滚：** 直接升级即可。回滚后旧版本不认识 `tool_use` 和 `client_task`，忽略它们。

## 三十三、批量管理用户、连带解封、二次验证 30 分钟内不重复

**批量操作（用户管理，电脑宽度）：** 勾选用户后，底部工具栏有「启用」「禁用」「删除」，点了先弹确认框，列出用户名。一次最多 100 个（一页）。

- 每个账号单独判断权限、单独生效、单独写一条审计日志，和单个操作的效果一样。同级或更高级别的账号（管理员看管理员、root）不能勾选；接口收到这样的账号也会跳过，在 `failed` 里写明原因，不影响其他账号。被拒绝和出错的账号也各写一条失败的审计日志；
- 勾选跟着用户走：列表刷新、换排序后勾的还是同一个人。只处理当前页看得见的勾选；
- 「删除」是永久删除，和单个删除一样，不能恢复；
- 接口 `POST /api/user/manage/batch`：`{"ids":[…],"action":"enable|disable|delete","include_linked":false}`，需要范围为 `admin.user.batch` 的二次验证凭证，凭证绑定这一批账号和操作，换一个账号就不能用。返回 `changed`、`linked_changed`、`unchanged`（本来就是这个状态）、`failed`、`remaining`。处理超过 45 秒就停下（nginx 默认 60 秒断开），没处理的数量在 `remaining` 里，页面会提示再操作一次。

**连带解封：** 「连带用户」指邀请滥用规则一起自动封掉、现在还被封着的邀请人和被邀请人。

- 启用一个有连带用户的账号时，确认框里有「同时解封和该用户一起被封的 N 个账号」，默认不勾。解封邀请人：连带的是他邀请的人；解封被邀请人：连带的是邀请人和同一批的其他被邀请人；
- 已经解封过、但连带的人还被封着的账号（邀请人、被邀请人都算），操作菜单里有「解封连带用户」；
- 先处理连带的账号，最后处理勾选的账号。中途停下或有账号失败时，再操作一次就会接着处理剩下的；
- 批量启用时也有这个选项。解封的账号以后都不会再被这条规则自动封禁（和以前单个启用一样）。管理员手动禁用的账号没有这种封禁记录，不算连带。用户列表接口多返回 `linked_ban_count`。

**二次验证 30 分钟内不重复：** 通过一次二次验证后，同一个浏览器登录里，30 分钟内管理其他用户（启用、禁用、删除、批量、改角色、改密码和权限、改邮箱、重置 2FA 和 Passkey、解绑）不再弹验证框；用 2FA 或 Passkey 验证的，查看渠道密钥也不再弹（渠道密钥只认这两种，用密码验证的看不了）。从验证通过时算起，中间的操作不会延长。改角色会先弹确认框。

- **自己账号的安全设置每次都要验证：** 改密码、2FA、Passkey、绑定和解绑、访问令牌、注销账号。root 在用户管理里改自己的账号也一样；
- 这些情况要重新验证：换浏览器或重新登录、退出登录、改了自己的密码或 2FA、验证之后新开了 2FA 或 Passkey（密码验证的不再算数）、2FA 被锁定。访问令牌（PAT）没有这 30 分钟，每次都要验证；
- 每个操作仍然要一张只能用一次、绑定这个操作的凭证，只是不用再输密码或验证码；审计日志里的验证方式写「近期已验证」。相关接口 `POST /api/verify/session`；
- **安全上的取舍：** 这 30 分钟里，能操作你这个浏览器登录的人也能做上面的管理操作。离开电脑前请锁屏或退出登录。时间写死在 `service.StepUpWindow`，没有做成设置。

**升级与回滚：** `user_sessions` 表多两列（`verified_at`、`verified_method`），启动时自动加，已登录的用户不受影响，第一次操作时验证一次。回滚安全：旧版本忽略这两列，恢复为每次都验证，没有批量按钮。多个节点滚动升级期间，请求落到旧节点时，这些操作可能直接报错（旧节点不认识「近期已验证」和批量接口），全部节点升级完就正常。

## 三十四、邀请返利：好友每次充值、订阅、使用兑换码，邀请者得一份

**在哪设置：** 系统设置 → 计费 →「额度设置」，在「邀请奖励只有不使用才过期」下面。管理员可以改。

| 设置项 | 选项键 | 默认值 | 取值 | 含义 |
|---|---|---|---|---|
| 好友充值返利（%） | `InviteCommissionPercent` | 5 | 0 ～ 100，最多两位小数 | 好友每次充值，邀请者得到这个比例的额度，向下取整；`0` = 关闭 |
| 返利上限（额度） | `InviteCommissionCapQuota` | 0 | 0 ～ 9007199254740991（内部额度单位，默认 500000 = $1） | `0` = 不限 |
| 上限的计算方式 | `InviteCommissionCapScope` | `recharge` | `recharge` 每次充值单独计算 / `invitee` 同一个好友累计 / `inviter` 同一个邀请者累计 | 只有设置了上限才起作用 |
| 只算这个时间之后注册的好友 | `InviteCommissionSince` | `1798195020`（北京时间 2026-12-25 18:37） | Unix 时间（秒），`0` ～ 253402300799 | 在这之前注册的好友，充值不返利；`0`（页面上清空）= 所有好友都算 |

页面上改了几项就一起保存（`PUT /api/option/invite_commission`），要么都生效，要么都不生效，不会出现新比例已经生效、上限还没存上的情况。

**升级后默认就是开的（5%），只算北京时间 2026-12-25 18:37 之后注册的好友：** 在这之前邀请来的好友，以后充值也不返利。想把老好友也算上，就把时间改早或者清空，从下一次充值起生效，之前的充值不补发。不想要返利就把比例设成 0。没有注册时间的很老的账号按「更早注册」处理。

**哪些算：**

| 好友做了什么 | 按多少算 |
|---|---|
| 在线充值（易支付、Stripe、Creem、Waffo、Waffo Pancake，以及管理员「补单」） | 到账额度，不含充值活动赠送的部分。用了活动折扣的订单按到账额度算，不按实付算 |
| 付款购买订阅 | 套餐价格 × 每单位额度。易支付是按套餐价格的数字直接收人民币等本地货币的，所以先除以支付网关里的「价格（本地货币/美元）」（`Price`）再算，和同样的钱拿去充值一样 |
| 使用兑换码 | 兑换码的额度（免费发出去的兑换码也算；名称以「空回退款-」开头的不算，见下） |

**不算：** 名称以「空回退款-」开头的兑换码（独立的空回退款程序生成的，是退还已经花掉的额度，不是充值）、用余额购买的订阅（余额充进来时已经返过一次）、管理员直接绑定的订阅、后台加减额度、签到、邀请奖励、注册赠送。

**怎么到账：** 充值成功后马上进邀请者的「邀请额度」（钱包 →「推荐计划」），和邀请者奖励一样由邀请者自己转到余额；**返利永不过期**，不受「邀请奖励有效期」影响，也不受「邀请奖励充值门槛」影响。邀请者的使用日志（充值类型）里每次有一条「好友充值返利 …」「好友订阅返利 …」「好友使用兑换码返利 …」，不写好友是谁；被上限减少时后面写「已达到返利上限」，返利为 0 时不写日志。由返利能反推好友充了多少，所以和其他充值记录一样，副管理员看不到这些日志。「推荐计划」里写明当前比例、上限和已得返利；邀请者自己是起点之前注册的，还会写明「只算 … 之后注册的好友」。开了返利后，即使「邀请者奖励」设成 0，注册时「邀请」人数也会加 1。

**规则细节：**
- 比例按充值那一刻的设置算，上限按发放那一刻的设置算；改设置不影响已经发的返利。累计上限从启用返利起一直累计；
- 同一笔充值只返一次，支付回调重复通知、多个节点同时处理也一样；同一个邀请者的多笔返利排队发放，不会一起越过上限；
- 充值和返利记录在同一个数据库事务里写入，发放在充值提交之后单独进行：发放失败不影响好友的充值，主节点每分钟补发一次还没发的。返利记录写不进去时（例如表还没建好），充值照常到账，这一笔没有返利，服务器日志写「充值 … 没有邀请返利」；
- 没有在「支付网关」确认合规条款时只记录不发放，确认后由主节点在约 1 分钟内补发；
- 邀请者的账号已删除：不返，记录标为 `void`。邀请者被禁用：照常记到邀请额度，解封后能用；
- 返利发出后不会因为好友退款而自动收回（系统里本来就没有充值退款流程）。需要收回时在用户管理里减额度，扣的是**钱包余额**，不是邀请额度：余额可能变成负数，等邀请者把返利转到余额后抵平。

**收回不该返的返利：** 第一版（没有 `InviteCommissionSince`）给老好友和空回退款的兑换码也返了。所有节点都更新之后（想改起点的话先在后台改好），在任意一台上运行（同一个数据库只用运行一次，重复运行也不会多扣）：

```bash
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api invite-commission revoke
```

这是预览，列出每个邀请者要收回多少，不改任何东西。中途断掉就再运行一次。确认后在最后加 `--apply` 执行。它按当前的设置找出不该返的（好友在起点之前注册，或者是空回退款的兑换码）：先扣邀请额度，已经转到余额的再扣余额；两边都不会扣成负数，也不动有有效期的奖励，已经花掉的收不回来，会列出来。服务器开着批量写入（`BATCH_UPDATE_ENABLED`）时，扣完余额会再等一轮写入（间隔加 5 秒），发现有用户因为还没入账的消费变成负数，就把多扣的还回去，这段时间不要中断命令。对应的使用日志先删除，返利记录标为 `revoked`，不再计入「已得返利」和累计上限。起点之后注册的好友的返利不受影响。

**查某个邀请者的返利（MySQL；PostgreSQL 把 `FROM_UNIXTIME(x)` 换成 `to_timestamp(x)`）：**

```sql
SELECT id, invitee_id, ref_type, ref_id, base_quota, rate_bp/100.0 AS percent, quota, status,
       FROM_UNIXTIME(created_at) AS recharged, FROM_UNIXTIME(granted_at) AS granted
FROM invite_commissions WHERE inviter_id = <用户ID> ORDER BY id DESC LIMIT 50;
```

`ref_type`：`topup` 对应 `top_ups.id`、`subscription` 对应 `subscription_orders.id`、`redemption` 对应 `redemptions.id`；`base_quota` 是好友这次的额度，`quota` 是实际返的。

**升级与回滚：** 启动时自动新建 `invite_commissions` 表，不改别的表。滚动升级时，还没更新的节点不认识起点，仍会给老好友返，所以收回命令要等所有节点都更新后再运行；回滚到没有起点的版本同样会恢复给老好友返。多个节点时先升级主节点（没有设置 `NODE_TYPE=slave` 的那台），再升级从节点：从节点不建表，先升级从节点的话，表建好之前落到它上面的充值照常到账，但没有返利。回滚安全：旧版本忽略这张表，已发的返利还在邀请额度里，只是不再返新的。

## 三十五、横幅公告

**是什么：** 每个页面顶栏下面的一条细横幅，前面有个喇叭图标，没有关闭按钮，登录和未登录的人都能看到。显示在控制台、首页（包括自定义 HTML 和网址首页）、模型广场、排行榜、关于、协议页，以及登录、注册、找回密码等页面；初始化向导和整页的错误页（404、500 等）上没有。

**怎么设置：** 「系统设置 → 站点 → 系统公告」最下面的「横幅公告」：填内容、打开「显示横幅」、点「保存横幅」。能改系统公告的管理员都能改。默认关闭。

- 最多 500 个字符（算法和控制台公告一样，中文一个字算 1，表情符号多数算 2）。内容为空时不能打开；
- 只能写纯文本，HTML 和 Markdown 会原样显示。换行保留，`http://`、`https://` 开头的网址变成链接，在新标签页打开；中文域名的网址只显示成文字，要能点就写成 `xn--` 开头的形式；
- 文字太长会自动换行。手机上最多显示约 4 行，电脑上约 6 行，窗口很矮时（比如手机横过来）只有 1 行，再多就在横幅里滚动；
- 和系统公告、弹窗公告（第二十七节）互不影响，可以同时用。横幅不记录谁看过，关掉开关就不再显示。

**开着的页面：** 不用刷新。横幅跟着弹窗公告已有的每分钟检查走（`GET /api/notice/popup/state` 的返回多带一个 `banner` 字段），没有新增请求：改了、关了，前台的页面约 1 分钟内跟着变，切回标签页时马上检查。多个节点时，其他节点要等下一次设置同步。

**版面：** 控制台里横幅占自己的高度，侧边栏和内容区相应变矮，不会出现整页滚动条。首页、模型广场等页面的横幅在页面最上方，往下滚动时一起滚走。自定义 HTML、网址页面平时从窗口最顶端开始（压在顶栏后面），有横幅时改成从横幅下面开始，不会被挡住；如果页面自己在顶部留了给顶栏的空白，会多出一段空白。没有横幅时，所有页面的版面和以前完全一样。

**接口与升级：** 设置项 `console_setting.banner_enabled`、`console_setting.banner_content`；`GET /api/status` 只在显示横幅时带 `banner`（去掉首尾空白的文字）。没有数据库结构变化。回滚安全：旧版本忽略这两个设置项，再升级时原来的内容还在。

## 三十六、用户给自己的令牌设置速率限制

**是什么：** 用户在「API 密钥」里新建或编辑密钥时，「额度设置」下面可以填「速率限制（次）」和「每多少分钟」，例如 1 次 / 每 1 分钟。留空或 0 = 不限制，**默认不限制**，升级前的密钥也都不限制。设置了限制的密钥，列表里名称下面会写「1 次 / 1 分钟」。适合把密钥发给别人用、或防止密钥泄露后被刷。

- 次数 1 ～ 10000，时间 1 ～ 1440 分钟（1 天）；
- 按密钥单独计数，同一个用户的不同密钥互不影响。新建时一次创建多个密钥，每个都有自己的限制；
- 每一次模型请求算一次，**失败的也算**（网关不支持、只会报错的接口如 `/v1/files` 也算）；网关内部换渠道重试不多算。被限制拒绝的不算，提前重试不会延长等待时间；
- **不算的：** 查询模型列表、余额、令牌用量，查询任务结果和下载结果，网页里的「游乐场」（用的是登录身份，不是密钥）；
- **实时语音（`/v1/realtime`）按连接算：** 建立一次连接算一次，之后不管产生多少次回复都不再算，改了限制从下一次连接起生效。要防止发出去的密钥用实时语音，在密钥的模型限制里去掉这类模型。Responses 的 WebSocket 不是这样，每个 `response.create` 都算一次；
- 时间是滑动的：任意连续 N 分钟内都不会超过设置的次数，不会在整点附近放过两倍；
- 超过时返回 429，说明是密钥的速率限制、多少秒后可以再试，并带 `Retry-After` 头。很多客户端会在一次对话里自动多发几个请求（生成标题、压缩历史、工具调用，见第三十二节），1 分钟 1 次可能连一次对话都不够，这时把次数调大。

**和站点限流的关系：** 与「模型请求限流」（总限流、分组、单个模型）同时生效，先查令牌自己的限制，再查站点的，所以被令牌限制拒绝的请求不会占用站点限流的次数，不影响同一个用户的其他密钥。例外：同一个地址既能提交又能查询的插件原生接口（目前是 Vertex 的 `…/models/模型名:predictLongRunning`）要读完请求才知道是不是提交，所以先查站点的。站点限流没开时，令牌的限制照样有效。

**多个节点：** 开了 Redis 时所有节点合在一起算，时间用 Redis 的时钟；没有 Redis 时每个节点各算各的，重启清零。Redis 出故障时改为在本节点内存里算（和 API 层、按用户的限流一样，由 `RATE_LIMIT_REDIS_FAILURE` 控制，设成 `reject` 时拒绝请求）。「模型请求限流」没有这个回退，开着时 Redis 出故障，模型请求仍然返回 500，和令牌的限制无关。改了限制马上生效。

**接口：** `POST /api/token/`、`PUT /api/token/` 多两个字段 `rate_limit_count`、`rate_limit_minutes`；更新时不传就保留原来的值，旧的脚本不会把它清掉。审计日志里显示「修改字段：速率限制」。

**升级与回滚：** `tokens` 表多两列（`rate_limit_count`、`rate_limit_minutes`，默认 0），启动时自动加，已有密钥不受影响。回滚安全：旧版本忽略这两列，限制不再生效，再升级时原来的设置还在。多个节点滚动升级期间，旧节点不执行这个限制，用旧节点的页面编辑密钥也不会清掉它。

## 三十七、空回退款：没有输出却扣了费的请求，用户自己退回余额

**是什么：** 请求扣了费、模型却没有输出任何内容（空回），用户可以在控制台「个人 → 空回退款」（「钱包」下面）查询最近 N 天的这类请求，核对金额后一键把费用退回余额。它取代独立的空回退款程序，不再发兑换码。每个请求只能退一次。

**在哪设置：** 系统设置 → 计费 →「空回退款」。**默认关闭，而且必须先设起始时间才能开启**，关闭时用户看不到这个页面。管理员可以改，副管理员看不到。

| 设置项 | 选项键 | 默认值 | 取值 | 含义 |
|---|---|---|---|---|
| 允许用户申请空回退款 | `empty_refund_setting.enabled` | `false` | `true` / `false` | 总开关 |
| 每人每日退款上限 | `empty_refund_setting.daily_limit_quota` | 150000000（$300） | 1 ～ 9007199254740991（内部额度单位，默认 500000 = $1） | 每人每个北京时间自然日最多退多少 |
| 最多可查天数 | `empty_refund_setting.max_days` | 90 | 1 ～ 365 | 用户最多能退多少天以内的请求。下面的起始时间比它近时，只能查到起始时间，设置页会写明现在实际能查几天 |
| 只退这个时间之后的请求 | `empty_refund_setting.start_time` | 0（没有设置） | Unix 时间（秒），0 ～ 253402300799 | 更早的请求一律不退。`0` 时即使开关打开也不生效 |
| 退还被拒绝的请求 | `empty_refund_setting.refund_refused` | `true` | `true` / `false` | 模型拒绝回答、或被内容过滤拦截而没有输出的请求退不退 |
| 退还客户端提前断开的请求 | `empty_refund_setting.refund_aborted` | `false` | `true` / `false` | 一个字都没出、客户端就断开的请求退不退（出过字的一律不退，和这个开关无关）。用户可以故意在出第一个字之前断开再来退款，而上游照样收你的钱，所以默认不退，只退等了很久才断开的（见下一行）。手机切到后台、用户那边的代理或 CDN 等太久断开，也算客户端断开 |
| 等太久才断开的也退（秒） | `empty_refund_setting.aborted_wait_seconds` | 30 | 0 ～ 3600 | 上一个开关关着时，客户端断开的请求如果已经等了这么多秒、一个字都没出，仍然退：故意断开骗退款的不会等，等这么久的是模型一直没有回应。`0` 表示都不退。用日志里的耗时判断，以前的日志也算 |
| 不退款的模型 | `empty_refund_setting.excluded_models` | 空 | 最多 2000 个字符 | 每行一个，模型名里包含这段文字就不退，不区分大小写。只能写普通文字，不支持正则 |

页面上改了几项就一起保存（`PUT /api/option/empty_refund`），要么都生效，要么都不生效。没有用过别的退款系统的站点，起始时间选「从什么时候的请求开始可以退」就行。

**哪些退、哪些不退：** 只看使用日志里「消费」类型、输出 token 是 0、输入 token 和扣费都大于 0 的记录，从上到下先符合哪条就按哪条：

| 情况 | 结果 |
|---|---|
| 不扣费分组的请求（第十一节）、管理员的渠道测试、渠道开了「无输出失败不扣费」而没有扣钱的请求（第五十二节） | 不退，本来就没扣钱 |
| 订阅付的 | 不退。订阅额度用完、改扣钱包的那部分退，只退从钱包扣的 |
| 不是文字接口（向量、重排、图片、音频、审核等），模型名像这类模型，或者在「不退款的模型」里 | 不退 |
| 其实有回答：调用了工具、返回了图片或音频、上游把有文字的回答报成 0 token；或者请求本身就不要输出（最大输出设为 0、Codex 预先加载提示词；发给 Claude 格式上游时网关会把 0 换成默认值，所以不算） | 不退 |
| 模型拒绝回答、被内容过滤拦截 | 看开关，默认退 |
| 一个字都没出、客户端就断开 | 断开前等了 30 秒以上的退，更早断开的不退；秒数可以改，也可以打开开关全部退 |
| 其他 | 按日志里的扣费全额退 |

最近 10 秒内的请求要等下一次查询。用户的页面只列出能退的请求，不显示哪些不能退、为什么；有人问起时，在使用日志里看那条请求的详情，对照上面的表。

**已知限制：**
- 「其实有回答」是网关从这个版本起记在日志里的（`admin_info.answered`，只有管理员看得到）。升级前的日志没有这个标记，只能按输出 token 数判断：上游把有文字的回答报成 0 token 的，会被当成空回退掉。这种模型写进「不退款的模型」。旧日志里名字带 `-image` 或 `nano-banana` 的模型、已经正常结束的 WebSocket 请求一律不退；
- 有些渠道类型的回答（主要是流式的）认不出来，升级后也只能按 token 数判断（工具调用除外）：Ollama、Cohere、Coze、讯飞、Cloudflare、PaLM、腾讯、百度、Dify、旧版智谱和 AWS Bedrock。其中 Coze、讯飞、PaLM、腾讯和旧版智谱也不记录客户端提前断开，对应的开关管不到它们（Ollama、Cohere、Cloudflare 和 AWS Bedrock 从 1.0 起会记录，以前的日志里没有）；
- 流式回答按上游发来的内容判断有没有输出，不是按转换以后发给用户的内容。换格式时丢掉的部分（例如 OpenAI 格式渠道返回的图片，发给 Claude 或 Gemini 格式的客户端）也算有回答，输出 token 又报成 0 时不退，可以在用户管理里手动加额度；
- 「退还被拒绝的请求」按上游给的结束原因判断。OpenAI 格式的回答用 `refusal` 字段写了拒绝的话、结束原因却是正常结束的，网关认不出是拒绝，输出 token 又报成 0 时，关掉这个开关也照样退；
- Claude 的提示词全部命中缓存时，日志里的输入 token 是 0，不退；
- 没有开「记录配额使用量」时没有日志，也就没有东西可退；
- 用会过期的奖励额度付的空回，退回来是不过期的余额。

**怎么算：**
- 每日上限按北京时间 0 点重置，和服务器时区无关。额度不够时先退较早的请求，放不下的可以改天再退；已收回的退款不占当天的上限；
- 单个请求就超过每日上限的，用户自己退不了。可以在用户管理里手动加额度，或者临时调高上限让他退。手动加的不算退过，以后上限调高了，这个请求他还能再退一次；
- 一次最多退约 1 万个请求，页面列出最近的 500 个，更多的退完再查。查询超过 30 秒会提示选更短的时间范围。查询和退款合起来每人 20 分钟 20 次（`CRITICAL_RATE_LIMIT` 那一组环境变量）；
- 确认时金额和刚才看到的不一样（比如另一个页面刚退过、设置改了），不会退，会显示新的结果让用户重新确认；同一个用户同时点几次、多个节点同时处理，也只退一次。

**不算充值：** 退款是普通余额。没有邀请返利，不计入邀请奖励的充值门槛、分组充值门槛和累计充值，也不会变成签到的付费用户。用户的「已用额度」会减掉退的部分；令牌额度、渠道用量、看板数据和原来的使用日志都不变。用户的使用日志里多一条退款类型的记录「退还 N 个没有输出的请求」。

**看退款：** 设置页下面的「退款概况」把本站退的和旧退款系统退的分开算。旧系统的是导入进来的记录，以前用兑换码退的，本站不会再付钱；没有导入过，就只显示本站的。已收回的退款都不算在合计里。
- **三个合计：**「今天退回」（北京时间今天，只算本站）、「本站累计退回」、「旧退款系统退过」（带最后一笔的时间）。导入当天旧系统退的也算在「旧退款系统退过」里，不算「今天退回」；
- **退款最多的用户**（十个）：默认是本站近 30 天的，可以换成全部时间，或者换成旧系统的。「已用额度」是用户至今一共用掉的、没有减退款，所以比用户管理里的多出本站退给他的部分（退到余额时「已用额度」会减掉，旧系统用兑换码退的没有减）。下面的百分比是这一行的退款占它的多少，超过一半标红，这种用户基本靠退款在用。选「近 30 天」时，百分比也是和至今一共用掉的比。旧系统退过本来没扣钱的请求，所以可能超过 100%；
- **全部退款：** 可以按用户名或用户 ID 查（彻底删掉的用户只能用 ID），按全部 / 本站 / 旧系统和时间筛选。上面的合计是筛出来的所有退款，不只是这一页；已收回的另外列出。点「退款最多的用户」里的用户名，这里就列出他的退款，合计和那一行一致。

用脚本读接口的：`GET /api/empty_refund/overview` 原来的 `today`、`total`、`top_users` 还在，仍然是两边合在一起的；分开的在 `site` 和 `imported` 里。`GET /api/empty_refund/` 多了合计 `sums`，还可以加 `source=site` 或 `source=imported`、`days=<最近几天>`、`user_id=<用户 ID>`。

**替一个用户退掉全部空回：** 在任意一台服务器上运行（同一个数据库只用运行一次），`<用户名>` 换成他的用户名：

```bash
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api empty-refund user <用户名>
```

这是预览，不改任何东西：列出能退多少请求、多少钱、按模型分别多少、哪些不退，还有以前已经退过多少。没问题就在最后加 `--apply` 再运行一次，钱直接加到余额，和用户自己退的一样出现在「退款概况」和他的「退款记录」里，退错了用「收回」（收回的是整笔，里面的请求以后也不能再退；超过 1 万个请求会分成几笔）。
- 从最早的一条使用日志开始查，不受最多可查天数、每日上限和起始时间限制，总开关关着也能用；哪些退、哪些不退还是按上面的规则和设置。退的金额算进他今天的上限；
- 每个请求只退一次，重复运行、中途断了再运行都不会多退；
- 以前在用户管理里手动加额度补过的请求不算退过，会再退一次；
- **起始时间之前的请求要当心：** 旧空回退款程序可能退过，只是这里没有记录；日志搬过家、编号变了的，很早以前没有请求 ID 的日志，本站退过的也认不出来。预览会单独列出这部分有多少，还会列出旧程序给过他、但查不到是退哪些请求的兑换码。不想退这部分，预览和 `--apply` 都加上 `--after-start-time`；
- 用户很多日志、又没有建第四十节的索引时要几分钟，期间网站照常使用。

**渠道故障，退掉一段时间的费用并补偿：** 某些模型在一段时间里出故障时，把所有用户这段时间调用它们的费用全额退回（有没有回答都退），还可以给每个用户加一笔补偿。在任意一台服务器上运行（同一个数据库只用运行一次），先预览：

```bash
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api outage-refund --model '<模型名的开头>' --from '2026-01-02 15:00' --to '2026-01-02 18:30' --bonus 50
```

没问题就在最后加 `--apply` 再运行一次。
- 时间是北京时间，按请求结束的时间算，两头都包含，最长 7 天，结束时间不能是将来的；`--model` 是使用日志里模型名的开头，要加引号；`--bonus` 是每人补偿多少美元（1 美元 = 500000 内部额度，改过「单位美元额度」的按改过的算），不写就只退款；
- 预览列出每个用户退多少、补偿多少，最后是合计。每人一笔，一次写完；中途断了再运行一次会接着退，但断的那一刻正在退的那个人，使用日志里可能少一条说明（钱不会错），所以尽量不要中断；
- 每个请求只退一次：以前空回退过的不再退，这次退过的以后也不能再申请空回退款。时间有重叠的，每人只补偿一次，不管是不是同一批模型、补偿多少，所以 `--bonus` 要一次填对；
- 从钱包扣的退到余额，订阅付的退回订阅额度（订阅已经到期或自动重置过的不退；你在后台手动重置过的认不出来，会再退一次）。不扣费分组的请求没有费用可退，但用户有补偿；
- 请求全部失败、没有扣过费的用户默认没有补偿，预览会写有多少个，加上 `--include-failed` 就一起补偿。只认得使用日志里有「错误」记录的（要开 `ERROR_LOG_ENABLED`）：请求发到渠道才失败的有记录；没有可用渠道、余额不足、参数写错、被网关直接拒绝的没有记录，不算在内；
- 只退对话一类的请求。视频、图片、音乐任务不退：失败的任务网关已经自己退过。已禁用和已删除的用户不退也不补偿，管理员的渠道测试不算；
- 不算充值，不占用户当天的空回退款上限，也不出现在「退款概况」里。用户在使用日志里看到一条退款记录，写明退了多少个请求、补偿多少。记录在 `outage_refunds` 表里，**没有收回的命令**，加 `--apply` 之前请先看清预览的合计；
- 令牌自己的剩余额度、渠道用量和看板数据不变。

**收回退款：** 在「全部退款」里点「收回」：
- 从用户的钱包余额里扣掉，已用额度加回去，余额可能变成负数。用户的使用日志里会有一条说明，审计日志也会记；
- 从旧系统导入的退款，钱在兑换码里：兑换码还没兑换就直接禁用，钱包不动；已经兑换的不能收回；
- 不能收回同级或更高级别管理员的退款，超级管理员不受限制。收回后不能撤销；
- 收回过的请求以后也不能再退。想让用户重新申请某个请求，先收回那笔退款，再删掉这个请求的记录（没有收回就删，会退两次）：

```sql
DELETE FROM empty_refund_logs WHERE log_key = 'req:<请求 ID>';
```

**从旧的空回退款程序切换，按顺序做：**

1. 把所有节点更新到新版本，先不要开启「空回退款」。
2. 停掉旧程序。旧程序还开着的时候，同一个请求两边都能退，会退两次。
3. 让 new-api 的数据库账号能读旧程序的库（两个库要在同一个 MySQL 上）。new-api 用的是 `root` 就不用做；否则用管理员账号执行。先查这个账号的主机：`SELECT user, host FROM mysql.user WHERE user = '<SQL_DSN 里的用户名>';`，下面的用户名和主机照查到的写（主机不是 `SQL_DSN` 里的数据库地址；查到几行就每行授权一次）：

   ```sql
   GRANT SELECT ON `refund_system`.* TO '<new-api 的数据库用户>'@'%';
   ```

4. 看旧程序的 `.env`：`EXTRA_NO_REFUND_MODELS` 里的模型抄到「不退款的模型」，每行一个，原来是正则的要改成普通文字；`LOG_START_TIME` 如果不到 90 天，填进起始时间。保存，但还不要打开开关。
5. 预览，不改任何东西（`refund_system` 是旧程序的数据库名，改过的换成自己的）：

   ```bash
   docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api empty-refund import refund_system
   ```

6. 数字没问题，在最后加 `--apply` 再运行一次。
7. 刷新设置页面（刚导入时旧页面还显示「未设置」），确认起始时间就是第 6 步命令显示的时间，不要自己填或改；还没有显示就等一分钟再刷新。然后打开开关，保存。

导入做的事：旧程序的每个兑换码变成一笔退款记录，它退过的请求（包括后来撤销的）在这里都不能再退；不改动任何人的余额，今天在旧程序退的也算进今天的上限。导入的记录在「退款概况」里单独算在旧系统名下，不是本站又退了一次。可以重复运行，导过的不会重复，之后在旧程序撤销的会跟着变成已收回；上次导入时旧程序还在写、没读全的退款，会补上缺的请求；中途出错，排除原因后再运行一次。起始时间没有设的话，它会设成 90 天前；旧程序清空过数据库的，会往后挪到清空的时间，因为更早退过哪些已经查不到了。**导入后不要把起始时间往前改。**只想给某一个用户退更早的，用上面的 `empty-refund user`。

- 运行时每隔几秒显示一次进度。旧记录成批读取和写入，不会一笔一次往返；122 万个请求，数据库往返 0.02 秒时导入约 6 分钟，0.11 秒时约 20 分钟；进度停在一处几十秒不动、数据库负载升高，就先停掉（`pkill -f 'empty-refund import'`，按 Ctrl+C 停不掉 `docker exec` 里的程序）再查原因。每次只查 500 个日志编号并指定用主键：编号太多时 MySQL 的 `range_optimizer_max_mem_size` 不够用，会把整张日志表翻一遍。中途断了再运行一次，导过的不会重复。这个命令和 `invite-commission` 不显示慢查询日志（`SLOW SQL`），要看就加上 `-e SQL_SLOW_THRESHOLD_MS=200`；
- 提示「有 N 个请求两边都退过」：旧程序没停或旧记录没导入就开了这里，这些请求已经退了两次，没有重复导入。要收回重复的钱，见下面；
- 提示「有 N 个请求的使用日志已经清理掉了」：正常，日志没了本来就不能再退；
- 提示「没有导入」：旧程序用的不是这个网关的日志，或者日志迁移过，编号对不上。这时不导入，把起始时间设成停用旧程序的时间；
- 使用日志存在 ClickHouse 里，或者主库不是 MySQL，都不能导入，同样把起始时间设成停用旧程序的时间；
- 提示 `Database error, please contact the administrator`：看它前面那行数据库日志里的编号。`mysql error 1049` 是库名写错了；`mysql error 1142` 是第 3 步的授权没做好，或者没有授权又写错了库名。

**收回重复退的钱：** 先预览，列出每个用户重复了几个请求、多少钱：

```bash
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api empty-refund take-back refund_system
```

没问题就在最后加 `--apply` 再运行一次。它只从余额扣掉这里重复退的部分（余额不够会变成负数，和后台的「收回」一样），同一笔里没有重复的请求不受影响；用户的使用日志里会多一条说明。旧兑换码还没人兑换、它的请求又全部在这里退过时，不扣余额，改为作废这个兑换码。扣过的不会再扣，这些请求以后也不能再退。旧程序撤销过的，或者兑换码没人用过而且已经失效的，不算重复。导入前后都可以运行，最好在导入之后，因为导入之前还可能出现新的重复。不要用后台的「收回」处理重复：它收回整笔，里面没有重复的请求以后也不能再退。

用户还没兑换的旧兑换码照样能用，有效期不变。导入过的，在他的「退款记录」里还能看到和复制；没有导入的，用户在这里看不到，由超级管理员在「兑换码」页面按名称搜索「空回退款-<用户名>」查给他。这些兑换码在兑换时仍然按兑换码算（不返利，但计入付费签到、邀请奖励门槛和累计充值），最多 30 天后就都过期了。

**和旧程序的区别：**
- 不扣费分组的请求和渠道测试不再退：用户没付钱，旧程序退了等于白送；
- 订阅付的请求，旧程序按全额退成余额，现在只退从钱包扣的部分；
- 向量、重排、语音、图片按请求的接口判断，旧程序只看模型名，名字没写全的会漏掉；
- 有工具调用、图片、没计数的文字，或者本来就不要输出的请求不再退；
- 直接退到余额，不用兑换码，也就没有 30 天有效期，别人也拿不走；
- 每次都显示金额、要用户确认，不再是满 $10 才确认；
- 一个字都没出、客户端就断开的请求，旧程序会退，现在默认不退（有开关）；
- 不再按日志文字里的关键词判断：现在的日志不把原因写在那里，那些词本来就匹配不到。改用上面两个开关；
- 退款后「已用额度」会减少，和网关自己的退款一样。

**查询（MySQL；PostgreSQL 把 `FROM_UNIXTIME(x)` 换成 `to_timestamp(x)`，`UNIX_TIMESTAMP()` 换成 `EXTRACT(EPOCH FROM now())`）：**

```sql
-- 某个用户的退款（legacy_code 是旧程序的兑换码，直接退到余额的是 NULL）
SELECT id, status, quota, log_count, FROM_UNIXTIME(created_at) AS refunded, revoked_at, legacy_code
FROM empty_refunds WHERE user_id = <用户ID> ORDER BY id DESC LIMIT 50;

-- 某笔退款的请求
SELECT log_key, model_name, prompt_tokens, quota, FROM_UNIXTIME(log_time) AS requested
FROM empty_refund_logs WHERE refund_id = <退款ID> ORDER BY log_time DESC;

-- 最近 30 天本站退款最多的用户（旧系统退的把 IS NULL 换成 IS NOT NULL，并去掉时间条件）
SELECT r.user_id, u.username, COUNT(*) AS refunds, SUM(r.log_count) AS requests, SUM(r.quota) AS total
FROM empty_refunds r LEFT JOIN users u ON u.id = r.user_id
WHERE r.status = 'granted' AND r.legacy_code IS NULL AND r.created_at >= UNIX_TIMESTAMP() - 30 * 86400
GROUP BY r.user_id, u.username ORDER BY total DESC LIMIT 20;
```

`status`：`granted` 已退、`revoked` 已收回；额度都是内部单位。

**升级与回滚：** 启动时自动新建 `empty_refunds` 和 `empty_refund_logs` 两张表，不改别的表。多个节点时先升级主节点（没有设置 `NODE_TYPE=slave` 的那台），从节点不建表；表建好之前页面会报错，但不会退款。滚动升级期间旧节点写的日志没有 `answered` 标记，按升级前的日志处理，所以等所有节点都更新后再开启。回滚安全：旧版本忽略这两张表，已退的余额还在，再升级时记录还在，不会重复退。回滚后不要再启用旧程序：它不知道这里退过哪些，会再退一遍。

退过的请求按请求 ID 记，所以日志库换新的（`LOG_SQL_DSN`）、迁移到别的数据库，都不会重复退。例外是很老的、没有请求 ID 的日志，只能按日志编号认：迁移过这种日志的，把起始时间设成迁移的时间。日志存在 ClickHouse 时，没有请求 ID 的日志不能退。

## 三十八、订阅套餐：不能用余额购买，管理员可以手动分配

**不能用余额购买：** 系统设置 → 计费与支付 → 额度设置 →「允许用余额购买订阅」（`quota_setting.enable_subscription_balance_pay`），**默认关闭**。
- 关闭时所有套餐都不能用余额买，购买窗口里没有余额支付这一栏，直接调接口也会被拒绝。在线支付照常；套餐没有可用的在线支付方式时，窗口提示用户联系管理员开通；
- 打开后，再看每个套餐自己的「允许余额兑换」；
- 价格是 $0 的免费套餐不扣余额，不受这个开关限制，用户仍然可以自己领取；不想让用户领，就关掉这个套餐的「允许余额兑换」或者停用它；
- 已经买了的订阅不受影响。「额度用尽后允许使用钱包余额」是另一回事，也不受影响。

**手动分配：** 两个入口，效果一样，要有「充值与订阅管理」的管理权限（副管理员没有）：
- 「订阅管理」页面，套餐右边的「分配给用户」：按用户名、邮箱或用户 ID 搜索，点「分配」再确认。最多列出 20 个，太多时要输入得更完整；已删除的账号不能分配。用户已经有这个套餐的有效订阅时，确认窗口会写有几个；
- 「用户」页面，用户右边的菜单 →「管理订阅」：选套餐，点「新增订阅」。作废、删除、重置额度也在这里。

分配后立即生效，有效期、额度、升级分组都按套餐设置，不扣用户的钱，不产生邀请返利。手动分配不受套餐「限购」的限制，但分配的会算进用户自己购买时的次数。套餐会升级分组时，到期前再分配一次（续期）也可以：几个订阅全部到期后，用户才回到原来的分组。禁用的套餐没有订阅的用户看不到、谁都买不了，仍然可以手动分配，适合只由你发放的套餐。

**禁用（下架）套餐：** 「订阅管理」里套餐右边的禁用按钮。禁用后：
- 没有订阅过的用户看不到它，也买不了（在线支付、余额支付、直接调接口都会被拒绝）；
- 正在订阅的用户在钱包页仍能看到套餐的名称、价格和内容，按钮显示「已停售」，不能再买。额度、按期重置、升级的分组都照常，直到到期；
- 订阅到期或作废后，这个套餐不再对他展示，只在「我的订阅」的记录里保留名称；
- 禁用之前已经打开支付页面、之后才付款的订单照常开通。用 Stripe 自动续费的订阅会继续扣款和续期，要停就到 Stripe 后台取消；
- 重新启用后恢复销售。用户已经打开的页面要刷新才会变化。

**升级与回滚：** 不改数据库。回滚到旧版本后没有这个开关，又可以用余额购买，那时要到每个套餐里关掉「允许余额兑换」。

## 三十九、页面一直转圈、刷新一下就好

**原因：** 网页的一次读取要经过「浏览器 → 服务器 → 数据库」。其中一条连接丢包或卡住时，这次读取要等几秒到几十秒，而新发的请求马上就有结果，所以手动刷新就好了。数据库用公网地址时最常见：读数据多的查询会遇到，重启后各种缓存是空的，更容易遇到。

**程序现在怎么做：**

- 浏览器：各个列表和基本信息的读取（API 密钥、使用日志、渠道、用户、钱包、订阅、空回退款记录、模型广场、个人信息、系统状态）3 秒没有结果就自动再发一次，先回来的算数，另一次取消。只重发一次，只用于不改数据的读取；保存、支付、渠道测试、日志统计和导出不重发，每分钟有次数限制的密钥搜索和空回检测也不重发。用户在这 3 秒内退出或换了账号时不重发。真的很慢的查询因此可能多执行一次；
- 模型广场的价格：每分钟或渠道、价格有改动时重新读取。以前读取卡住时所有访客一起等，现在最多等 3 秒，先用上一份（不超过 10 分钟），读完后换成新的。计费不用这份列表，不受影响。渠道改动也不再等正在进行的读取；
- 状态条见第三十节「数据库连接偶尔卡住时」。
- 连接 MySQL（`model/mysql_dial.go`）：以前每条连接最多用 60 秒就换新的，每条新连接都要重新查一次域名。查域名的包丢一个要等 5 秒，建立连接的第一个包丢一个要等 1、3、7 秒，看起来就是「无论查什么都偶尔卡住」。现在记住数据库的地址，超过 1 分钟时先用旧地址、同时在后台重新查；1 秒没连上就另起一次（会重新查地址，数据库换了地址也能连上），最多 4 次，先连上的算数，最多等 30 秒。已经连上之后才卡住的，仍然靠上面几条。
- 连接池：闲置 60 秒的连接照旧关闭（外部数据库前面的 NAT 或负载均衡会断开空闲连接），一直在用的最多用 10 分钟（`SQL_MAX_LIFETIME`，以前默认 60 秒，单独设置过的以设置为准），少重新连接；
- 已经连上的连接突然断掉、又没有任何通知（NAT 重启、线路中断）：以前 Linux 要等 15 分钟左右才放弃；而且相同的 SQL 共用一份「预处理语句」，第一个请求卡在断掉的连接上时，**这台服务器上所有用同一句 SQL 的请求都跟着一起等**，看起来就是所有页面都打不开。现在 15 秒没有任何回应就断开（`mysqlUnansweredFor`，只在 Linux 上有效），时限内会探测 4 次，线路偶尔丢包不会误断；闲置的连接 20 秒左右就能发现已经断了；语句的参数由程序自己填好再发，不再共用预处理语句，每条语句也少一次往返，事务里的语句少一半。跑得久但线路正常的查询不受影响，数据库所在的系统会一直回应。
- 新连接：连上了但数据库一直不说话（切换主备、负载均衡后面没有机器）时，以前没有时限，现在连接加登录一共最多 15 秒；
- 到上游的连接（`service/http_client.go`）：同样会悄悄断掉，连接池又会把它依次交给下一个请求。现在 30 秒没有任何回应就断开，回答慢但线路正常的上游不受影响；
- `SQL_DSN` 里写了 `interpolateParams=false`，或字符集不是 utf8 系列（例如 `gbk`）时，仍用以前的预处理语句。

**根本的解决办法：** 服务器和数据库在同一个云、同一个地区、同一个私有网络时，把 `SQL_DSN` 里的地址改成数据库的内网地址。不在同一个云的服务器只能走公网，程序只能减少影响。

**怎么看是不是这个原因：** 日志里同一时间只有个别查询很慢（`SLOW SQL`，几秒到几十秒），其他查询正常，就是连接卡住；所有查询一起变慢，是数据库太忙。

| 断开一条连接后，6 个请求用同一句 SQL | 以前 | 现在 |
|---|---|---|
| 用到断掉的连接的那一个 | 40 秒以上（测试的上限） | 15 秒后报错，再试就正常 |
| 其他 5 个 | 40 秒以上（测试的上限） | 0.2–0.5 秒 |

**升级与回滚：** 不改数据库，没有新设置。

## 四十、日志很多时：查日志、统计和空回检测很慢

**原因：** 使用日志几百万条以上时，两类查询要读大量日志：右上角的统计（要把时间范围内的日志加起来），和空回检测（要在一个用户的全部日志里找没有输出的）。空回检测超过 30 秒就提示「查询超时」。

**做法：** 给日志表加三个索引，只需要做一次。同一个命令也给看板数据加两个索引（见第四十六节），并把查日志用的七个索引重建成带时间的（见第四十八节）；以前运行过的，更新后再运行一次，只做还没做的。所有服务器共用一个数据库时，在任意一台上运行。先看要占多少磁盘：

```bash
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api log-index
```

它显示日志大约有多少条、要新建和重建哪些索引、建好后多占多少、建的时候要留出多少空余（排序要用临时文件，重建时新旧两份并存）和大约多久，不做任何改动。到云数据库的控制台确认磁盘剩余空间够用，再在最后加 `--apply` 开始建。磁盘写满会让整个数据库停止写入，**空间不够就先扩容**。

- 建的时候网站照常使用，日志照常写入。300 万条约 20 秒，日志越多越久；数据库的磁盘和 CPU 会忙一阵，最好在人少的时候运行；
- 索引一个一个建。每个开始和结束时各要锁一下那张表，等锁的时候写入也要跟着排队。所以动手前先看有没有查询已经占着那张表 3 秒以上，有就显示「等它结束」和那条查询，不去抢锁；每次最多等 10 分钟，还在就停下，到数据库控制台的会话管理里结束那条查询，再运行一次。收尾时碰上慢查询，等 10 秒就放弃，这一个要重新建，最多 5 次，已经建好的不受影响。建的时候不要打开管理员的使用日志页面选很长的时间范围，也不要导出日志；
- 中途断了（窗口关掉、网络断开），再运行一次同样的命令接着建，直到显示「索引都建好了」。数据库里还在建的那个会等它建完，不会重复建；
- 日志存在 ClickHouse 里的不需要给日志建，命令只建看板数据的两个；
- 程序升级时不会自动建：日志多的时候要几分钟，启动会一直等着。以后换了新的日志库，要再运行一次；
- MySQL 上不想要这三个索引时直接删除，不要改成 `INVISIBLE`：查询点名用它们，删掉了 MySQL 会自己另选索引，只是看不见时会读整张表。第四十八节重建的七个不要删：任何版本启动时发现名字不在，都会在启动过程中重新建，日志多时启动要等很久。

| 300 万条日志，MySQL 8.0 | 建之前 | 建之后 |
|---|---|---|
| 查一个大用户（30 万条）30 天的统计 | 6.1 秒 | 0.2 秒 |
| 同一个用户按密钥筛选的统计 | 5.7 秒以上 | 0.2 秒 |
| 全站 30 天的统计 | 4.8 秒 | 1.1 秒，有小时汇总后 0.01 秒 |
| 大用户的空回检测（第一页） | 4.9 秒 | 0.1 秒 |

**一次最多查 30 秒：** 脚本用接口查列表、计数和统计时，超过 30 秒就停止，返回「查询日志超时，请选择更短的时间范围」（HTTP 400）。以前没有上限，页面关掉后数据库还会一直查到底，几分钟里拖慢所有人。网页从第四十八节起改成一段一段地查，每次约 2 秒，不再出现这个提示。日志导出每次读 1,000 条，每次最多 30 秒，总时间不限（见第四十六节）。

**全站统计用小时汇总：** 不带筛选条件的全站统计要把时间范围内的日志全部加起来，日志很多时即使有索引也可能超过 30 秒。现在每个小时结束 15 分钟后，把这一小时的全站消费加好，在日志库的 `log_hours` 表里存一行；统计时已经存好的小时直接相加，只有还没存的时间（一般是最近一两个小时和首尾的零头）才去加日志，结果和逐条相加一样。

- 由后台任务「使用日志汇总」每 15 分钟做一次，多台服务器同一时间只有一台在做。升级后第一次要从新到旧补齐以前的小时（最多 400 天），一次读一天（30 秒内读不完就减半），读多久就歇多久，不会让数据库一直忙；没补完时，统计里还没补到的部分照旧去加日志，可能仍然超时，过几分钟再看；
- 清理旧日志后，最早一条日志之前的小时不再计入，和以前一样；
- 直接在数据库里删改以前的消费日志，汇总不会跟着变。需要重算时，删掉 `log_hours` 里那几个小时的行，下一次任务会重新加，`log_hour_usages` 里的也一起重算；
- 按渠道、模型、分组筛选的统计从第四十八节起也用小时汇总（表 `log_hour_usages`）；按用户、令牌筛选的还是加日志。日志存在 ClickHouse 里的不用汇总。

**按用户名查日志：** 现在先找到叫这个名字的账号，再按账号编号查，所以会包括他改名之前的日志；没有账号叫这个名字时，和以前一样按日志里记的名字查。带 `%` 的模糊搜索也和以前一样。账号删除后，别人又注册了同一个名字时，搜这个名字只会查到现在这个账号的日志；要连旧账号的一起查，在名字后面加 `%`。用户自己看的统计同样改成按账号编号算。

**撤销：** 不想要这些索引时，在数据库里删掉 `idx_logs_user_usage`、`idx_logs_time_usage`、`idx_logs_user_empty`，程序不受影响，只是变慢。回滚到旧版本不用删。

## 四十一、模型定价：批量改价、粘贴价格表、恢复上次的价格

**在哪：** 系统设置 → 计费与支付 → 模型定价 →「模型价格」。所有批量操作都只放进「未保存的修改」，要按「保存模型价格」、看过新旧价格的对照表再确认，才会生效。一次保存全部成功或全部不变。

**选模型：** 勾选后换搜索词、换筛选都不会丢，列表下方的操作栏写着一共勾了几个、其中几个没显示在当前结果里。结果有好几页时，表格上方可以「选择全部 N 个结果」。工具栏多了「供应商」筛选（查不到供应商的归到「未知供应商」）；「价格状态」里选「未设置价格」，可以勾选已启用但还没有价格的模型。

**批量改价（操作栏上的按钮）：**

| 方式 | 做什么 |
|---|---|
| 统一价格 | 按 token（输入、输出、缓存读取、缓存写入）或按次，填一次用到所有勾选的模型。缓存价留空 = 缓存的 token 按输入价收费，填 0 才是免费 |
| 按比例涨跌 | 填百分比（+10、-20）或倍率（1.1、0.8）。总是从**已保存的**价格算起，没保存之前按两次不会叠加；阶梯价、时段价和请求规则保留 |
| 复制某个模型 | 把一个模型已保存的价格用到勾选的模型。来源还是旧倍率的，由服务器先换算成表达式再复制；服务器说不能换算时显示原因，不做任何修改 |

- 统一价格、复制和粘贴用新价格整个替换旧价格：按 token 的写成计费表达式，按次的写成按次价格，旧倍率不再保留；
- 对话框里先列出：会失去阶梯价、规则、缓存价或图片音频价格的模型，计费方式会变的，跟随内置价格的（改后固定），NovelAI 价格表开着时不起作用的，已经有未保存修改的，以及每个跳过的模型和原因；
- **跳过的：** 任务模型（视频、音乐等插件按用量计费的，要单独设置），按比例时价格公式特殊、没有保存过价格或插件有各自价格的模型；还有改了也不会生效的：
  - 名字以 `-*` 结尾的行（例如 `gpt-4-gizmo-*`）代表一批模型，服务器在这种行上只认按次价格和旧倍率，所以不能给它设按 token 的价格，可以按次或按比例；
  - 反过来，按次价格和旧倍率由 `-*` 行决定的模型（例如 `gpt-4-gizmo-abc`），自己只能设按 token 的价格；
  - Midjourney（`mj_` 开头和 `swap_face`）只能按次。

**粘贴价格表（工具栏）：** 每行「模型名、输入、输出、缓存读取、缓存写入」，后两列可以不写。从表格软件直接复制（制表符分隔），也可以用逗号或分号。单位在对话框里选美元或站点货币，用大字显示。第一行是标题会自动跳过；标题写的列顺序、货币或单位（例如「每 1K」）和这里不一致时，整张表都不采用，并说明是哪一列。有问题的行按行号列出原因（没有这个模型、重复、不是数字、负数、任务模型、小数用了逗号、货币符号和单位不一致），其余的行照常采用；同一个模型出现两次时两行都不用。用逗号分隔、分不清逗号是不是小数点的行（例如 `模型,0,13` 或 `模型,0,5,1,5`）也不采用。

**改错了：** 保存后右上角出现「恢复上次保存前的价格」（手机在「⋯」里），把上一次保存（包括重置价格、全部转换为计费表达式）改过的模型放回原来的价格，核对后再保存一次。原来没有价格的恢复成没有价格，原来跟随内置价格的恢复跟随。全部转换放回的是转换那一刻服务器上的价格，不是页面上显示的旧价格。只记得最近一次，**离开这个页面就没有了**。

**没保存上，或者不知道存没存上：** 服务器没有回应时（超时、504、断网），页面会自己去问服务器存进去没有。存上了就和平常一样显示「已保存」，也可以照常用「恢复上次保存前的价格」。其他情况，页面上方会说明，并有「重新加载定价」按钮：

- 还不能确定存没存上：未保存的修改都还在。可以直接再保存一次同样的价格，也可以点「重新加载定价」，页面会再问一次并告诉你结果（见第四十三节）；
- 这时如果撤掉了一部分修改、又保存成功了别的价格，提示会一直留着，因为前一次保存可能还会改动撤掉的那几个模型。查到它其实存进去了，页面会列出这些模型，并显示服务器上的价格；不想要的话，用「恢复上次保存前的价格」放回去；
- 有人在这个页面打开后改过同一个模型：这次什么都没保存，页面列出每一个被改过的模型。重新加载后，其他模型未保存的修改还在，被别人改过的那几个保留别人保存的价格，要改的话再改一次；
- 有的价格服务器不接受：这次什么都没保存，页面列出每一个有问题的模型和原因，改好后再保存。

有未保存的价格时离开或刷新页面，会先问一声。

**别人同时在改价格：** 每次打开这个页面、换到别的设置再回来，都会重新读一遍价格；自己保存成功后，后台也会重读一遍，把别人改过的价格显示出来。自己还没保存的修改都还在；只有别人也改过的模型保留别人的价格，页面会把它们列出来。

**升级与回滚：** 只改网页，不改数据库，没有新设置。

## 四十二、保存渠道很慢，或者存不上

**原因：** 以前保存一个渠道要和数据库来回几十次：先存渠道，再把它在能力表（`abilities`，记录哪个分组能用哪个模型）里的行全部删掉、每 50 行一批重新写进去，然后把所有渠道和整张能力表读回内存，读完才回答。数据库离得远时每次来回都要等，渠道和模型多时光是读回来就有好几 MB。批量操作对每个渠道都这样做一遍，很容易超过反向代理的 60 秒。中间断线时，渠道存上了而能力表没有写完，页面却可能显示成功。

**现在怎么做：**

- 渠道、能力表和「通知其他服务器」一起存，要么全部存上，要么什么都没存，页面显示的和数据库里的一致。能力表只写有变化的行；
- 遇到死锁、锁等待超时或连接断开，自动从头再试，最多 3 次。提交的那一刻断线时，先查有没有存上再回答；数据库正在关闭、连接被管理员结束、数据库前面的代理断线，也按断线处理，不会存上了却提示失败；
- 先写数据库，再改这台服务器的内存，而且只改保存的那几个渠道，马上生效。整表刷新放到后台，同一时间最多一个；其他服务器照旧几秒内更新；
- 时间限制只管「数据库多久不回答一条语句」（15 秒），不管整个保存用多久：一次添加几百个渠道、线路又慢时，只要数据库还在回答就一直存下去；
- 批量启用、禁用、删除、设置标签、按标签编辑和修复一致性：分成小份，每份一个事务，最多 100 个渠道、约 2 万行能力表。某一份存不上时一分为二再试，直到只剩出问题的那几个；其余的照常保存，提示里写出是哪几个、为什么，操作记录里写的是真正改了的个数。数据库连不上或者一直失败时，剩下的不再试。拖动排序是一个事务，要么全部完成，要么都没变；
- 上游出错时的自动禁用：先在内存里停用，请求不等数据库；存不进数据库时，下次整表刷新会恢复，再出错时再禁用。整表刷新进行到一半时发生自动禁用，也不会盖掉别的服务器刚改的内容；
- 「修复渠道一致性」只改有差别的行，可以随时运行，不会再出现「修到一半所有模型都不可用」。

| 300 个渠道，每个 60 个模型、5 个分组；数据库来回 40 毫秒、带宽 10 Mbit/s | 以前 | 现在 |
|---|---|---|
| 保存编辑 | 23 次来回，5.9 秒 | 9 次，0.4 秒 |
| 表格里改优先级 | 23 次，5.9 秒 | 10 次，0.4 秒 |
| 启用或禁用 | 16 次，5.6 秒 | 8 次，0.4 秒 |
| 添加 | 15 次，0.6 秒（要等下次刷新才生效） | 7 次，0.3 秒（马上生效） |
| 批量禁用 20 个 | 206 次，13.6 秒 | 9 次，0.4 秒 |
| 批量禁用 200 个 | 1597 次，71 秒 | 30 次，2 秒 |
| 给 20 个渠道设置标签 | 154 次，11.3 秒 | 8 次，0.6 秒 |
| 按标签改 20 个渠道的模型 | 193 次，13.0 秒 | 21 次，1.7 秒 |
| 拖动排序 | 63 次，7.2 秒 | 7 次，0.5 秒 |
| 修复渠道一致性 | 5105 次，217 秒 | 23 次，6.5 秒 |
| 一次添加 500 个渠道 | 3015 次，139 秒 | 164 次，16 秒 |
| 按标签把 100 个渠道（每个 100 个模型）换成另外 100 个模型 | 1307 次，59 秒 | 91 次，10 秒 |

**保存超时或断线：** 控制台给每次保存一个编号。60 秒没有回答或连接断了，会用编号去查：存上了按成功处理；服务器还在存就继续等（最多 10 分钟）；都不是就先把这次保存撤回，再提示「什么都没有保存，请重试」。撤回以后，就算那次请求这时才到数据库也存不进去，所以重试不会做两遍，例如不会多删一个密钥。查不到时请刷新页面确认。添加和复制渠道时再点一次用的是同一个编号，不会添加两个；换一个窗口重新填写会算作新的渠道。按序号启用、禁用、删除密钥时，如果密钥个数和页面上的不一样，会拒绝并刷新列表。批量操作、标签和拖动排序断线后服务器可能还在存，请过几分钟刷新列表确认。

**页面上看到的：**

- 在表格里填的优先级和权重，保存期间显示填的值，存上以后马上是新值，存不上就变回原来的值。同一格连着改几次时一次一次地存，最后填的算数；
- 批量操作和删除还没存完时，按钮转圈、点不了，存完或者失败后恢复；
- 编辑窗口开着的时候，别人（或者自己在另一个窗口、在列表里）改了这个渠道的名称、优先级、权重、标签、模型、分组、模型映射、参数和请求头覆盖等，保存时不会被改回去，因为窗口只提交在里面改过的这些内容。各项设置没有改过也不会提交；API 地址、密钥、类型、改过的设置，以及代理、透传、系统提示词，还是以最后一次保存为准；
- 编辑标签时把标签名称清空，就是把标签从这些渠道上去掉；
- 数据库断开一会儿时，已经打开的页面和填了一半的窗口留在原地，不再跳到出错页面。

用脚本调接口时也可以带上请求头 `X-Save-Id`（自己生成的、每次保存不同的字符串，最多 128 个字符），之后用 `GET /api/channel/save/<编号>` 查询（`saved` 存上了，`running` 收到查询的这台服务器还在存），用 `DELETE /api/channel/save/<编号>`（1.0 起也可以 `POST /api/channel/save/<编号>/withdraw`）撤回（`saved` 说明已经存上、撤不回了，`withdrawn` 说明撤回了，这个编号不能再用）。编号和系统任务的历史记录一起清理，适合保存后马上查；撤回的在系统任务里显示为「已撤回的渠道保存」。

**长度限制：** 渠道的分组列表以前最多 64 个字符，分组多了就存不上，现在最多 1024 个；单个分组名称最多 64 个，模型名称最多 255 个，超过时直接提示。

**升级与回滚：**

- 第一次启动时自动把 `channels` 表的 `group` 列加长（MySQL 和 PostgreSQL，日志里有「channels.group 已从 64 个字符加宽到 1024 个字符」），渠道表很小，不到一秒；以后启动不再做。SQLite 不限制长度，不用改；
- 可以直接回滚：旧版本照常启动，不会把这一列改回去，已经存好的长分组列表照样能用；
- 多台服务器新旧版本同时运行也可以，互相能收到对方的改动。旧版本保存渠道还是老办法，全部升级后才都变快。

## 四十三、保存模型价格和系统设置：慢、存不上、提示不准

**以前的问题：** 保存一次价格要和数据库来回 23 次，还要把所有渠道的模型读一遍。数据库在公网上时要 1 到 5 秒，「一键转换」500 个模型要半分钟到一分多钟。反向代理等不及就报超时，其实已经存进去了；再点一次又提示「价格已被修改」。

**现在：**

| 操作（每个来回 40 毫秒） | 以前 | 现在 |
|---|---|---|
| 保存 1 个或 500 个模型的价格 | 23 个来回，约 1.4 秒 | 6 个来回，约 0.3 秒 |
| 同样的操作，带宽 10 Mbit/s | 约 5.4 秒 | 约 0.4 秒 |
| 保存一个普通设置（例如分组倍率） | 10 个来回，约 0.4 秒 | 6 个来回，约 0.3 秒 |
| 一张表单改了 5 个设置 | 60 个来回，约 2.4 秒 | 10 个来回，约 0.4 秒 |
| 一键转换 500 个模型（其中 250 个要转换） | 775 个来回，约 37 秒 | 10 个来回，约 0.5 秒 |

- 保存后，处理这次保存的服务器马上按新价格计费，价格页也马上是新价格；其他服务器约 3 秒内跟上，和以前一样；
- 按钮在保存完成时就恢复，列表在后台刷新，别人改过的价格也会显示出来；这时接着改别的价格，不会被刷新冲掉；
- 没收到服务器的回应（超时、断网，或者数据库断开、服务器自己也说不准）时，网页会去查价格存进去没有，然后显示「已保存」，或者「现在还不能确定」：断网后服务器可能还在保存，这时再保存一次同样的价格就行，不会重复，也不会再提示冲突；在模型定价页也可以点「重新加载定价」再查一次。服务器收到请求 50 秒后还没存进去就会放弃，所以过了一分钟还没有，网页才说「没有保存，请再试一次」；
- 一次改很多模型时，仍然是全部保存或全部不保存；没保存时，页面列出每一个有问题的模型和原因；
- 数据库死锁、等锁超时、连接断开时，程序自己重试，最多 3 次。日志里的「数据库出错，保存重试」就是这种情况，偶尔出现不用管，经常出现说明到数据库的网络不稳；
- 保存设置（例如分组倍率）时，如果数据库的回答丢了，程序会先查存进去没有，再告诉你结果；只有最后一步的回答丢了、又一直连不上数据库时，才提示「不知道有没有存上」，等数据库恢复后再保存一次就好；
- 等不到回答而放弃的写入，之后就算又到了数据库（例如经过 SSH 隧道或负载均衡时），也不会生效，不会把后来保存的值改回去；
- 删除模型时同时勾选「同时从所有渠道移除」和「同时移除定价」：渠道越多越久，所以整个操作不限时间，只要数据库还在回答就一直做下去，也不会存一半；这段时间里保存价格要排队，等太久会提示没有保存；
- 单条语句最多等 15 秒没有回答就断开重来（和第四十二节一样），所以数据库卡住时，一般一分钟之内就会有结果，不会一直转圈。网站地址和 Passkey 域名也这样保存。存好以后还要写一条操作记录，也最多等 15 秒；没写进去时，日志里有「审计日志写入失败」，设置本身已经存好；
- 系统设置里一张表单改了几项时一起保存，全部成功或全部不变。以前一项一项存，中间断了会只存一部分。没有变化的设置不再写数据库。

**页面提示「有些已保存的价格无法使用」：** 数据库 `options` 表里有内容被改坏了，一般是手工改过数据库。其他价格照常使用，照常能保存。

- 写着某几个模型「保存的内容不是价格」：在页面上重新保存这几个模型的价格就好。修好之前它们没有价格（以前会被当成 0，也就是免费）；
- 写着某一项「已损坏」：这一项里的价格都读不出来。正在运行的服务器继续用损坏之前的价格，**重启后就没有了**，所以修好之前不要重启。最好从备份里恢复这一行；没有备份时，用下面的请求整项重写（`key` 换成提示里的名字，`value` 是完整的 JSON，原来的内容会被替换）：

```bash
curl -X PUT https://<你的域名>/api/option/ \
  -H "Authorization: Bearer <root 的访问令牌>" -H "Content-Type: application/json" \
  -d '{"key":"CompletionRatio","value":"{\"模型名\":4}"}'
```

**接口（自己写脚本调用时）：**

- `PATCH /api/option/model_pricing`（1.0 起也可以用 `POST`，完全一样，网页用的是 POST）：成功时 `data.entries` 是保存后的价格；失败时 `data.errors` 列出每个模型（`conflict` 被别人改过、`invalid` 价格无效、`damaged` 所在的设置已损坏）；
- `POST /api/option/model_pricing/check`：内容和上面相同，只查不改，`data.not_stored` 是还没有存进去的模型；
- `POST /api/option/model_pricing/convert_all`：`{"dry_run":true}` 只预览，`data.entries` 是这些模型现在的价格和版本；`{"dry_run":false,"expected_versions":{"模型名":"版本"}}` 保存，预览之后有价格被改过就什么都不转换（409）。不写 `expected_versions` 时和以前一样，按现在的价格直接转换；
- `PUT /api/option/`：`{"options":[{"key":…,"value":…},…]}` 一次保存多个设置。模型价格不能放在里面，要单独保存。

**升级与回滚：** 不改数据库，没有新设置。多台服务器要一起更新完：1.0 起，网页保存价格和请求策略、删除东西都用新的 POST 地址，发到还没更新的服务器会得到 404，什么都不会存，等全部更新完再操作即可。

## 四十四、用量不丢、订阅和限额渠道不排队

**要手动做的事（每台服务器一次）：** 服务器上的 `docker-compose.yml` 是部署时复制过去的，更新镜像不会改它。在 `new-api` 下面加两行：

```yaml
services:
  new-api:
    restart: always
    stop_grace_period: 60s              # 新增：和 image、restart 对齐
    environment:
      - BATCH_UPDATE_INTERVAL=30
      - SHUTDOWN_TIMEOUT_SECONDS=30     # 新增：和 environment 里其他变量对齐
```

已经写过这两项的改成上面的值。然后 `docker compose up -d`，再用 `docker compose config | grep -E 'stop_grace_period|SHUTDOWN_TIMEOUT'` 核对：应显示 `1m0s` 和 `30`。没有 `stop_grace_period` 时 Docker 只等 10 秒就强制结束。正在运行的旧容器还没有这个设置，加上以后的第一次更新，用第四十五节「停旧版本」的命令停它。

**改了什么：**

1. **批量更新**（用户余额、令牌额度、渠道已用，先在内存里攒 `BATCH_UPDATE_INTERVAL` 秒）：以前一行接一行写，每行 4 次往返，出错就丢，这部分用量没人付费。现在一行一条语句，8 行同时写，先写用户。肯定没写进去的留到下次；连接在等结果时断掉的，不知道有没有写进去，再写可能扣两次，所以不再写，日志里记下用户和数额。
2. **停机**：收到停止信号马上写一次，等请求结束时每 2 秒写一次，最后再写一次，看板数据也一样。超过 `SHUTDOWN_TIMEOUT_SECONDS` 还没结束的回复会断开，按已经输出的部分计费；WebSocket 会话在其他请求都结束后断开，同样计费。然后等失败请求和任务的退款、结算做完（最多 15 秒）再退出。最后仍写不进去、退不完的，逐条记在日志里。所有后台任务一收到停止信号就结束、交还租约，重启后马上可以再跑（1.0 以前只有查询任务和绘图结果的是这样，其他的要等旧的租约过期）。正在进行的「清理历史日志」会标成失败，要再点一次。
3. **订阅**：预扣时最后一步才锁订阅那一行，只锁一次往返，一个用户的很多并发请求不再一个等一个；结算也只锁一次往返。数据库出错就报错（500），不再当成「没有订阅」去扣钱包或返回 403。重置整个套餐的用量是一条语句，订阅用户的请求不用等它。
4. **设了限额的渠道**：用量先在内存里加起来，每 1.5 秒写一次，请求不再排队等那一行。本节点马上计入，其他节点最多约 12 秒后看到。每日重置按服务器自己的时区，每台的 `TZ` 要相同。
5. **有没有订阅**：这个判断在内存里保留 30 秒，用户和令牌信息都在缓存里时，钱包用户的请求发往上游之前不用查数据库。在一台服务器上购买、分配或取消订阅后，其他服务器最多晚 30 秒知道，这段时间里可能先扣钱包；钱包不够付时会先查一次数据库，有订阅就用订阅，不会因此拒绝请求。
6. **Redis**：连接串里没写超时时，连接、读、写各等 1 秒，等连接 2 秒，重试 1 次（以前每次调用最多等 16 秒）。一次超时后的 5 秒内，能用数据库或内存代替的调用直接用它们，之后先放一个调用去试。让缓存失效、登录锁定这类没有替代办法的，照旧每次都问 Redis。要更长的超时就写在连接串里。
7. **上游的 HTTP/2 连接**：30 秒没有收到数据就探测一次，15 秒没有应答就换新连接。以前一条断掉的连接会让这个上游的所有请求一直等约 15 分钟。慢但还活着的上游会应答，不受影响。`RELAY_HTTP2_PING_IDLE_TIMEOUT=0` 关闭。
8. **流式回复**：回复发完后，记账超过 30 秒时，不再把已经完整的回复断成「连接异常结束」。

**日志里出现这些行时要处理**（`DEFAULT_LANGUAGE=zh-CN` 时是中文）：

| 日志 | 意思 | 怎么做 |
|---|---|---|
| 批量更新：写入时连接断开，不知道有没有写进去，不会再写，请核对：用户 N（余额 …） | 这一笔可能扣了，也可能没扣 | 拿使用日志里这个用户这段时间的合计和余额变化对一下，没扣的手动补 |
| 退出时仍未写入数据库，请手动补上：用户 N（余额 …） | 停机时数据库一直连不上 | 按行里的数额手动调整。写着「设了限额的渠道」的是限额少算了，`channel_quota_limits` 里这个渠道的已用加上行里的数，不影响扣费 |
| 退出时还不知道有没有写进数据库，请核对：退还失败的请求 …（或结算请求 …、请求 … 的预扣、请求 … 没有结束） | 停机时这笔退款、结算或预扣还没做完 | 按请求编号查使用日志；订阅的预扣再查 `subscription_pre_consume_records`，状态是 `refunded` 就是已经退了。没退、没扣的按行里的数额手动调整 |
| 从用户 N 的订阅预扣 … 时连接断开（请求 …），稍后会查明，扣了就退还 | 请求失败了，还不知道订阅扣没扣 | 不用管，之后（最多约 13 分钟，停机时马上）会有「已退还」「没有预扣」或下一行；程序被强制结束、一直没有时，按下一行处理 |
| 查不到请求 … 有没有从订阅预扣 | 请求失败了，但不知道订阅扣没扣 | 按请求编号查 `subscription_pre_consume_records`，状态是 `consumed` 就把这个数额退回订阅 |
| 记录任务的计费日志失败（类型 …） | 任务的退款或差额已经算好，只是这条使用日志可能没存进去；行里有用户、额度、令牌和渠道 | 不用管，要核对时按行里的任务编号查 |
| 记录日志失败 | 这条使用日志可能没存进去，用户在日志里看不到这一笔，扣费不受影响 | 要核对时，同一个请求编号的上一行「记录消费日志」里有用户、模型和数额 |
| 看板数据：一条没有存进去 … | 看板少算了这一条，不影响扣费 | 不用管 |
| 批量更新：没有写入，留到下次写入 | 会自动补上 | 不用管；同一行一直出现时看后面的数据库错误 |

1.0 起，日志里的数据库错误不再写原文，只写编号，例如 `mysql error 1213`；有的行末只有一句 `Database error…`，编号一般在它前面那行数据库日志里。一定要看原文时，临时在 compose 里加 `DEBUG=true`，查完马上去掉，因为它会把请求内容也写进日志。

| 应用到数据库往返 40 毫秒，MySQL 8.0 | 以前 | 现在 |
|---|---|---|
| 写一次批量更新（100 用户、100 令牌、40 渠道） | 29.9 秒 | 1.5 秒 |
| 写一次批量更新（300 用户、300 令牌、40 渠道） | 79.3 秒 | 3.6 秒 |
| 写看板数据（300 行） | 12.7–25 秒 | 1.8–3.3 秒 |
| 写批量更新时断网 3 秒，100 个用户各 777：之后扣到的 | 0 个用户 | 99 个；结果不明的 8 个（其中 7 个已经扣到）都在日志里请人核对 |
| 一个订阅用户 1 个 / 40 个并发请求，发往上游前最多等 | 0.29 / 5.2 秒 | 0.21 / 1.9 秒 |
| 重置 300 个订阅用户；这时来的请求要等 | 12.5 秒；12.5 秒 | 0.2 秒；0.2 秒 |
| 限额渠道同时完成 100 个请求，记账各要等 | 中位数 4.3 秒，最长 8.4 秒 | 不等 |
| Redis 停住不回应时，60 个请求的首字 | 中位数 40 秒以上，27 个失败 | 中位数 0.2 秒，最长 2.8 秒，没有失败 |
| 上游的 HTTP/2 连接断掉后，恢复要 | 约 15 分钟 | 45 秒 |

**升级与回滚：** 不改表结构。回滚前先看有没有还没退的任务退款，见第四十五节最后的「回滚到旧版本」；其他数据不用改。`stop_grace_period` 和 `SHUTDOWN_TIMEOUT_SECONDS` 对旧版本也有好处，可以留着。

## 四十五、付款、退款和任务：数据库断一下，不丢钱也不重复算

**更新前要做一件事：看一遍语音模型的价格**，尤其是 `gpt-4o-mini-tts`，见下面「按次计费的语音合成和语音转写」。其他设置不用改，也不改表结构；几台服务器可以一台一台更新，每台都按下面的「停旧版本」做。

**停旧版本：** 旧版本（开了 `BATCH_UPDATE_ENABLED` 的）停机时最后写一次余额，写的这几秒到一分多钟里还在查任务。这时失败的任务和绘图，额度清零了，退款记录也写了，钱却只在内存里，跟着进程一起没了。新版本不会这样，但换掉每一台旧服务器时都可能发生一次，所以更新时要留下它的日志，更新后查一遍。

1. 每台服务器用这几条代替 `docker compose up -d`。`-t 300` 是最多等 5 分钟，旧容器一退出就继续；不写的话，没有 `stop_grace_period` 的旧容器 10 秒就被强制结束，内存里还没写的余额全丢：

   ```bash
   docker compose pull
   docker compose stop -t 300 new-api
   docker compose logs --no-log-prefix --since 15m new-api > old-server.log
   docker compose up -d
   grep -nE '退出前写入|批量更新开始|服务已退出|flushing batched|batch update started|server exited' old-server.log | tail -4
   ```

2. 看最后一行「退出前写入批量更新中尚未落库的额度变化」（英文 `flushing batched quota updates before exit`）。没有这一行的，是没开批量更新，不用查。它后面有「批量更新开始」就用那一行的时间，没有就用它自己的时间，作为下面的第一个时间；「服务已退出」的时间是第二个。两个都换成数据库的时区（`SELECT NOW()` 可以看到）：

   ```sql
   SELECT FROM_UNIXTIME(created_at), user_id, token_id, quota, JSON_UNQUOTE(JSON_EXTRACT(other, '$.task_id')) FROM logs
   WHERE type = 6 AND created_at BETWEEN UNIX_TIMESTAMP('2026-01-01 12:00:00') AND UNIX_TIMESTAMP('2026-01-01 12:00:05');
   ```

3. 没有结果就没事。查出来的每一条，钱都没到账，把 `quota` 加回用户余额；令牌设了额度的，令牌的剩余额度也加上。这几种除外：
   - 用订阅付的（`tasks` 表里这个任务的 `private_data` 写着 `"billing_source": "subscription"`），已经退回订阅，只补令牌；
   - 在第一个时间那一秒或下一秒的，可能已经到账：`old-server.log` 里它失败的那一行在「批量更新开始」后面的没到账，在前面的说不准。「退出前写入」后面有两行「批量更新开始」的，第二行之前退的也说不准；
   - 有几台服务器的，编号在 `old-server.log` 里搜不到的是别的服务器退的，已经到账。只有超时（`Task timed out`）的任务日志里不写编号：第一个时间之后有「sweepTimedOutTasks: 已把 N 个超时任务标记为失败」的，或者最后一行「任务进度轮询开始」后面没有「任务进度轮询完成」的，就是这台退的。

**付款回调：** Stripe、Creem、Waffo、Waffo Pancake 的回调，处理时数据库没回应就返回 503（1.0 以前是 500；Waffo 返回失败），支付平台会过一会儿再发一次。以前 Stripe 总是返回成功，Creem 和 Waffo Pancake 有时也是，平台不再发，钱付了却不到账。已经处理过的订单、本站没有的订单、别的支付方式的订单都返回成功，不会让平台一直重发。同一个订单不管回调几次只入账一次。过期、付款失败的通知同样处理。易支付和以前一样，失败返回 `fail`。

- 付了款但不能入账的订单（订单已过期、套餐或用户被删、超过限购次数）也返回成功，因为再发也一样。服务器日志里有一行错误，写着订单号和原因，需要手动补单；
- Waffo 的「付款进行中」「等待授权」通知不再把订单标成失败，以前这样的订单后来付成功了也不入账。

**扣费和退款：** 确定没写进数据库的错误（死锁、等锁超时、连不上、还没提交连接就断了）最多自动试 3 次。提交以后等结果时断掉的，不知道有没有生效，不会再试，免得算两次。最后还是没成功的写进服务器日志，搜下面这些字（没有设 `DEFAULT_LANGUAGE=zh-CN` 时日志是英文，搜 `settlement` 和 `not made`），每行都有用户、额度、请求或任务编号：

| 日志里的字 | 意思和处理 |
|---|---|
| `结算失败` | 请求已经回答，差额没扣或没退。「还差」是正数就从用户余额里减，负数就加；「结果不明: true」先核对用户余额的变化再决定 |
| `没有退还预扣` | 请求失败了，预扣的额度没退。写着 `wallet` 的给用户余额加回去，`subscription` 的是订阅用量，`token` 只影响令牌自己的剩余额度 |
| `预扣 … 额度时连接断开` | 不知道有没有扣。写着 `wallet` 的核对用户余额，`subscription` 的核对订阅用量，`token` 只影响令牌自己的剩余额度。请求被拒绝的，扣了就退回去；实时语音的会话算已经扣了，没扣到的补扣 |
| `补充的预扣没有退回` | 发送前补扣了额度、请求又没发出去的，或者实时语音的会话因为额度不够断开的，没退。写着 `wallet` 的给用户余额加回去，`subscription` 的减订阅用量 |
| `订阅 … 在结算 … 时用完` | 订阅不够付。写着「因为套餐不允许改扣余额」的不用管；写着「没有扣」、后面跟着错误的，是查不到套餐允不允许，剩下的没有扣，按行里的数额补扣；写着「不知道最后的 … 额度有没有扣」的，先核对订阅用量，没扣的补扣 |
| `失败的 Midjourney 任务 … 没有退款` | 标记失败和退款是同一个事务，没退成的任务仍然是未完成，下一轮（15 秒后）再试，不用手动补。同一个任务只出现一次、以后没有退款日志的，是用户已经删除或者余额到了上限，退不了 |
| `Midjourney 结算出错` | 绘图任务的扣费没做成，行里（英文）写着任务、用户、额度，用户和令牌各扣了没有。`charged to the user: false` 又是 `result unknown: true` 的，可能扣了却没有使用日志，核对用户余额，扣了的加回去 |
| `没有确认 Midjourney 任务` | 提交绘图时数据库断开，不知道存进去没有。请求按失败回答，不扣费；后来查到存进去了，就把它的额度清掉，失败时不会再退。没清成的有一行「会多退给用户」，从余额里减掉行里的数额 |
| `任务 … 结算失败` | 视频、图片等异步任务没退款或没补扣差额。失败任务的退款会自动再试（见下），包括「结果不明: true」的，不用手动补 |
| `数据库没有确认任务` | 提交任务时数据库断开，不知道任务存进去没有。预扣先不退，后台一直查，最多 15 分钟：存进去了就照常结算，没有就退还。后面又出现 `一直查不到任务` 的才要处理：按任务编号在 `tasks` 表里找，没有这个任务就把预扣加回用户余额。查的过程中程序重启的，也这样处理 |
| `改动余额或订阅的操作结果不明` | 见下面「结果不明」 |

结算确定失败时，使用日志记的是实际扣了多少（预扣的额度），日志的管理员信息里有 `settlement_failure`，写着本来应该扣多少。

**实时语音（`/v1/realtime`）的会话不再扣两次：** 以前每个回答扣一次，会话结束时又按整个会话再扣一次，使用日志只记后一次。按次计费和按表达式计费的模型，每个回答那一次还用错了价格。现在一个会话从余额或订阅、令牌里扣掉的，就是使用日志里的数额：

- 每个回答一结束就扣到「整个会话到现在的费用」，会话结束时只补差额。用户断开、上游断开、停机时也一样，说到一半的回答按已经输出的部分计费；
- 余额、令牌额度或订阅不够付刚结束的回答时，会话断开，和以前一样。订阅用完、套餐允许用余额的，接着扣余额；以前余额不够时，订阅用户的会话也会断开，现在不会；
- 按次计费的模型一个会话算一次，以前日志里记的是 0。上游一次都没有回答的会话（比如上游余额不足就断开）不收。

想把以前多扣的退给用户，可以先这样看每个用户多扣了大约多少（只对按倍率计费的模型准确，多扣的约等于日志里的数额）。30 是要查的天数，后面的时间改成更新完的时间：

```sql
SELECT user_id, model_name, COUNT(*), SUM(quota) FROM logs
WHERE type = 2 AND created_at BETWEEN UNIX_TIMESTAMP() - 30 * 86400 AND UNIX_TIMESTAMP('2026-01-01 12:00:00')
  AND other LIKE '%"ws":true%' AND other NOT LIKE '%"billing_source":"free_group"%'
GROUP BY user_id, model_name ORDER BY SUM(quota) DESC;
```

**按次计费的语音合成和语音转写，更新前要看一遍价格：** 用量里带音频 token 的请求，以前结算时价格算成 0，预扣也退回去了，等于没收费，日志里也是 0。现在按设定的价格收。在「系统设置 → 计费与支付 → 模型定价 → 模型价格」里看语音模型：

- **`gpt-4o-mini-tts` 是按次 0.30 美元的，先改掉再更新。** 这不是你设的，是旧版本自带的错价（0.3 本来是每百万 token 的倍率）。只要保存过模型价格，它就在你的数据库里，更新不会改它；更新以后每次请求真的会收 0.30 美元，而一秒钟的语音只该收约 0.0003 美元。改成按 Token：输入 0.6、输出 15 美元（每百万 token，等于 OpenAI 说的每分钟约 0.015 美元）；
- 更新以后也可以把 `gpt-4o-mini-tts` 自己的价格删除，它就用新版本自带的价格，和上面一样。从来没保存过模型价格的，更新以后就是这个价格；
- 其他语音模型有按次价格的，看看是不是想收这么多。

**异步任务：**

- 任务失败但退款没成功的，轮询时会自动补退，10 分钟后开始，最多试 3 天；退给用户、退给令牌和任务上的额度变化是同一个事务，不会退两次。退款日志没来得及写的也会补上，这期间任务上的额度显示为负数，是正常的。停机时会把正在退的那一笔退完；还没轮到的超时任务不会先标记失败，重启后马上接着处理；
- 退款和查询任务状态同时进行，每轮最多等退款 1 分钟。给某个用户退款时数据库一直没做成（比如他的余额被别的连接锁住），这个用户的退款停 10 分钟再试，不影响别人；
- 更新之前就失败、没退款的任务不会自动补，因为分不清哪些已经退过。所有服务器都更新完以后，可以这样找。把时间改成最后一台更新完的时间，按数据库的时区写（`SELECT NOW()` 可以看到）：

  ```sql
  SELECT task_id, user_id, quota, fail_reason FROM tasks
  WHERE status = 'FAILURE' AND quota > 0 AND created_at > UNIX_TIMESTAMP() - 30 * 86400
    AND updated_at < UNIX_TIMESTAMP('2026-01-01 12:00:00')
    AND COALESCE(CAST(private_data AS CHAR), '') NOT LIKE '%"refund_due": true%';
  ```

  **更新之后失败的任务不要手动补**，它们会自动退，手动加了就退两次，上面的条件已经排除。查出来的每一条，在使用日志里搜任务编号：除了提交时那条扣费，还有退款或差额记录的，已经退过或者按实际用量收过费，不用管（旧版本停机最后几秒的退款例外，见上面「停旧版本」）；只有提交时那条扣费的，手动加回余额。有的渠道任务失败也按用量收费，用量正好等于预扣时没有差额记录，这样的渠道先核对再加；

- 用 Midjourney 渠道的，更新之前渠道被删、失败却没退款的绘图可以这样找（退过的 `quota` 是 0；`submit_time` 是毫秒）。查出来的在使用日志里搜绘图编号，有退款记录的不用管（同样，旧版本停机最后几秒的例外），没有的手动加回余额：

  ```sql
  SELECT mj_id, user_id, quota, fail_reason, FROM_UNIXTIME(submit_time / 1000) FROM midjourneys
  WHERE status = 'FAILURE' AND progress = '100%' AND quota > 0 AND submit_time > (UNIX_TIMESTAMP() - 30 * 86400) * 1000;
  ```

- 渠道删掉后，它没完成的任务标记为失败并退款（以前不退）。只是停用渠道不受影响。Midjourney 绘图也一样，提交不到 1 分钟的留到下一轮；上游收了请求却没有给编号的绘图，以前只标记失败，现在也退；
- 一家上游不回应，不再拖住其他任务：同时查询最多 8 个渠道；一次查询 40 秒没有动静就放弃，最多 2 分钟；一个渠道每轮最多查 1 分钟，没查到的任务下一轮先查，下一轮由哪台服务器做都一样（位置记在后台任务的结果 `resume_after` 里）；一个渠道有多个凭证账号、按批查询的，按账号轮流。上游一直不回应时，每 10 分钟才算一次查询失败，按 `TASK_POLL_MAX_FAILURES` 的默认值 20，约 3 个多小时后任务失败并退款，上游恢复后重新计数。

**流式生成图片：** 用户的连接断开时，按请求的张数收费，因为上游已经全部生成了。以前上游恰好已经发完、只是还没转发给用户时，会只按送出去的张数收。

**结果不明：** 调整用户余额、分配套餐、用余额买套餐、生成兑换码时，如果数据库连接中断，页面会提示「不确定这次操作是否已生效」。**先看用户余额、订阅或兑换码列表，确认没生效再重做**，直接重做可能加两次。

**兑换码：** 一次生成的兑换码要么全部成功，要么一个都没有；兑换时不再故意等 0 到 3 秒。

**发邮件（SMTP）：** 连接最多等 10 秒，连接加发送一共 25 秒，超过就提示发送失败，不会自动再发。邮件服务器收下邮件后断开的，算发送成功。

**邀请码：** 新账号的邀请码是 8 位，以前是 4 位，账号多了容易重复，重复时注册会失败。已有的邀请码和邀请链接照常能用。

| 每次往返 40 毫秒，MySQL 8.0 | 以前 | 现在 |
|---|---|---|
| 生成 100 个兑换码 | 12.6 秒 | 0.3 秒 |
| 兑换一个兑换码 | 0.9 到 2.9 秒 | 0.5 秒 |
| 一家上游不回应时，其他 9 个渠道的任务状态 | 1 分钟后一个都没更新，最长要等 30 分钟 | 5 秒内全部更新 |
| 邮件服务器不回应 | 一直等 | 25 秒后提示失败 |

**回滚到旧版本：** 任务失败时退款没做成的（数据库出错），只有新版本会补退，旧版本不会再看这些任务，用户就一直拿不回这笔钱。停掉最后一台新版本之前先查：

```sql
SELECT task_id, user_id, quota, FROM_UNIXTIME(updated_at), private_data->>'$.billing_source', private_data->>'$.subscription_id', private_data->>'$.token_id' FROM tasks
WHERE status = 'FAILURE' AND quota <> 0 AND CAST(private_data AS CHAR) LIKE '%"refund_due": true%';
```

有结果就等新版本退完，失败后约 11 分钟开始退，查到没有结果再停；停完再查一次。时间（第四列）已经过了 3 天的不会再自动退，按下面手动处理。

已经回滚了才查到的：3 天以内，把一台服务器换回新版本，跑到查不出结果，最省事。不想换回去就手动处理：

- `quota` 是正数的还没退。`billing_source` 是 `wallet` 或空的，加回用户余额；`subscription` 的，从那个订阅的已用（`user_subscriptions.amount_used`）里减掉；`free_group` 的不用退。有 `token_id`、令牌又设了额度的，令牌的剩余额度也加上。然后 `UPDATE tasks SET quota = 0 WHERE task_id = '任务编号';`，不然以后再更新会又退一次；
- `quota` 是负数的钱已经退了，只差退款记录，不用管。

其他数据不用改。旧版本原来的问题会跟着回来，包括停机最后几秒的退款会丢，再更新时照样按「停旧版本」做。

## 四十六、看板、排行榜、日志列表：数据多了也不让人等

**原因：** 看板数据（表 `quota_data`，每小时、每个用户、模型、密钥、渠道一行）从来不清理，几百万行以后，读它的页面要把整张表过一遍。其中模型广场的价格接口也在等它：重启后第一个访客要等到这次汇总结束才看得到价格。

**要做的一件事：** 再运行一次第四十节的命令，它现在还会给 `quota_data` 建两个索引（先不带 `--apply` 看要占多少磁盘）：

```bash
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api log-index
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api log-index --apply
```

不建也能用，结果一样，只是慢；程序升级时不会自动建。已经建过日志的三个索引的，只会补这两个：`idx_quota_data_time_usage`、`idx_quota_data_user_usage`，每百万行约占 200 MB。想知道有多少行：`SELECT COUNT(*) FROM quota_data`。

**现在怎么做：**

- **模型广场：** 价格立即返回。「请求最多」「Token 最多」这两种排序用上一次读到的用量，不管多旧；没有时先按名称排。用量只在后台读，同一时间一次，启动后马上读一次，之后有人访问时每 5 分钟更新一次；
- **排行榜：** 有上一次的结果就立即返回，同时在后台生成新的。重启后第一次还没有结果时最多等 3 秒，还没好就提示「排行榜正在生成」，网页会自动再问几次。生成最多 30 秒；超时后 5 分钟内不再试，免得数据库一直忙；
- **看板：** 读 `quota_data` 的查询最多 30 秒，超时提示「读取用量数据超时，请选择更短的时间范围」（HTTP 400，网页不会自动再查）。以前没有上限，页面关了数据库还在查，网页又会自动重试，几条同样的慢查询一起跑；
- **看板「用户」：** 只返回用量最高的 50 个用户（页面最多也只显示 50 个），其他人每小时合成一行，接口里带 `others: true`，把所有行加起来仍然是全站的总数。按账号编号汇总，显示现在的用户名，改过名的用户不再分成两个；
- **看板「流向」：** 最多返回额度最高的 2,000 种组合，剩下的合成一行，图上算进「其他用户」「其他模型」等。这时筛选列表里只有这 2,000 种组合里出现过的名称，要找别的，缩短时间范围或用用户名筛选；
- 「用户」和管理员的「流向」同一个时间范围 1 分钟内直接用内存里的结果；
- **看板按用户名筛选：** 和日志一样，先找现在叫这个名字的账号，再按账号编号查，包括他改名之前的用量；没有账号叫这个名字时，按当时记下的名字查；
- **使用日志列表：** 看一个用户、或只按类型查时，先从索引里找出这一页的日志编号，再取这几条的完整内容。查很少见的类型（充值、退款）、看一个很久没用的用户的日志，不再把别人的日志整行整行翻过去。按渠道、分组、模型等查时，索引重建以前直接读，重建以后也先从索引里找编号（见第四十八节）。用户自己的列表也改成按时间排序（以前按编号），只有不同服务器的时钟差几秒时顺序才会不同；
- **日志导出：** 每次读 1,000 条，接着上一条往后读，第一批马上就有，页面关掉就停。某一次超过 30 秒时，换一种查法再试一次：下一批可能隔得很远（例如一个停用了几周的渠道），不再按时间往回翻，而是先找出全部符合的日志再排序。第四十八节的索引建好后，隔得再远也是直接找到，用不到这一步。还是超过 30 秒，导出以失败结束（最后一行写明原因），不会给一个看起来完整、其实只有一半的文件。SQLite 和 ClickHouse 仍然用一条查询读完；
- **任务日志、绘图日志：** 用户名一次查完（以前一个用户查一次），已删除的用户也显示名字；数据库出错时显示错误和重试按钮，不再显示成「没有记录」。总数和查过去的时间见第四十八节；
- **审计日志：** 和使用日志一样最多数到 1 万条，超过显示「10,000+」，可以继续翻页；一次查询最多 30 秒；
- **概览页的性能数据：** 数据库按模型加好再返回，结果在内存里用 30 秒以上，不再每打开一次读几万行；
- **上游价格同步选渠道：** 只读编号、名称、地址、状态和类型，不再把所有渠道的密钥和配置一起读出来。

| 162 万行 `quota_data`、80 万条日志，MySQL 8.0，到数据库来回 40 毫秒 | 以前 | 现在，没建索引 | 现在，建了索引 |
|---|---|---|---|
| 模型广场排序用的 7 天用量（以前访客要等） | 14.4 秒 | 1.7 秒，在后台 | 0.2 秒，在后台 |
| 排行榜「周」 / 29 天 | 23.4 / 30.4 秒 | 9.6 / 19.4 秒 | 0.7 / 2.8 秒 |
| 管理员看板 7 / 29 天 | 4.9 / 9.7 秒 | 2.2 / 8.2 秒 | 0.2 / 0.9 秒 |
| 大用户（占 7%）自己的看板 7 / 29 天 | 3.1 / 1.8 秒 | 1.0 / 2.5 秒 | 0.1 / 0.3 秒 |
| 看板「用户」29 天 | 11.1 秒，69 万行 | 14.4 秒，3.3 万行 | 1.5 秒，3.3 万行 |
| 看板「流向」7 天（测试数据的组合几乎不重复，比实际多） | 7.7 秒，25 万行 | 6.3 秒，2,001 行 | 4.8 秒，2,001 行 |
| 日志列表：24 天里的充值 | 1.5 秒 | — | 0.4 秒 |
| 日志列表：管理员查一个停用了 10 天的用户和一个模型 | 1.1 秒 | — | 0.2 秒 |
| 导出 24 天里的充值，第一行 | 1.0 秒 | — | 0.3 秒 |

全部日志的导出会比以前慢：每 1,000 条多一次来回，28.8 万条从 4 秒变成 19 秒。换来的是数据库不再为它排序整张表，也不会在页面关掉以后继续跑。

日志列表的几行是第四十八节以前测的。

「流向」没有能直接用的索引，几百万行时看一个月仍可能超过 30 秒，请选短一些的时间。

**接口：** `GET /api/data/users`、`/api/data/flow`、`/api/data/flow/self` 的行可能带 `others: true`；`GET /api/audit`、`/api/audit/self` 多了 `total_capped`（含义见第二十一节）；`GET /api/rankings` 在还没有结果时返回 503 和 `Retry-After: 3`；`GET /api/data/perf-metrics/summary` 不再带每个模型的状态条（不带 `recent_model` 时）。

**升级与回滚：** 不改表结构，没有新设置。不想要新索引时，在数据库里删掉那两个，程序不受影响。升级时已经打开的「用户」看板要刷新一次页面，否则「其他人」会显示成一个叫 unknown 的用户。

## 四十七、重启只要几秒；一家上游、一次断线不再拖住后台任务

**重启：** 以前每次启动都要把近 80 张表逐列、逐个索引检查一遍，数据库在公网上（往返 40 毫秒）时停机约 78 秒，崩溃后自动重启也一样。现在分两种：

- **表结构没变**（普通重启）：约 2 秒。程序在 `schema_checks` 表里记着上次检查时「程序要的」和「数据库里实际的」表结构，两样都没变才跳过。中间跑过别的版本、手动改过表、恢复过备份，实际的表结构对不上，会自动重新检查；
- **更新后的第一次**：检查全部表，约 7 秒，加上真正改表的时间。这次改了表的话，下一次启动还会再检查一遍，确认没有要改的了才记下来。

启动日志里能看到是哪一种：「数据库表结构和上次检查时一样，不再逐个检查……」或「检查 N 张表的结构用了……」。想强制检查一次，在 compose 的 `environment` 里加 `FORCE_SCHEMA_CHECK=true`，`docker compose up -d`，之后删掉。没有版本号的自己编译的程序也一样，改了模型或迁移代码会自动检查。

跳过的只有检查表结构。补登录版本、旧访问令牌的期限、Telegram 绑定这些每次都做，但先看有没有要补的：以前每次启动都会锁一下整张用户表，每个绑定了 Telegram 的用户还要往返三次。

几台服务器可以同时更新，日志另放一个数据库（`LOG_SQL_DSN`）时也一样：两台同时加同一列或同一个索引时，慢的那台过 3 秒再查一次，不再退出重来。只要表结构还在变就一直试下去，连续 3 次出错而表结构没有任何变化才退出。日志表很大、这次更新又要加几个索引时，几台都要等索引建完才启动完成。

**权限：**

- 数据库慢或断线时，后台每 30 秒重新读一次权限，不再让管理员的每个页面跟着等，读到之前照旧用上一份；
- 主节点启动时以前会先删掉管理员角色的全部权限再一条条加回来，别的服务器正好在这几秒里读权限，管理员就会有一阵子什么都打不开。现在只改不一样的，一次改完。

**自动测试渠道、检查上游模型：** 收了请求却不回答的上游，以前会让整轮测试停半小时以上，其他渠道都不测，自动禁用的也不会恢复。现在每个渠道最多 2 分钟，超时算测试失败，接着测下一个；「自动禁用」的响应时间设得更长时，上限是那个时间再加 10 秒。读上游的模型列表最多 30 秒。只生成图片、一次要两分钟以上的渠道，会被算作测试失败：在渠道里换一个快的测试模型，或者把响应时间调大。1.0 起，检查正在用的渠道和恢复被自动禁用的渠道可以分别设间隔（见第五十二节）。

**清理旧日志：** 每条语句删 2000 条（以前 100 条），两批之间停 0.1 秒，进度每 2 秒更新一次。一步失败会再试，最多 5 次，断一次线不用重新开始；数据库已经删完、只是回答丢了时，会重新数一遍再下结论，不会报失败。删掉的空间留给新日志用，**硬盘上的文件不会变小**；要真正还给硬盘，得重建日志表，另外安排。

**后台任务的租约：** 清理日志、测试渠道这类任务同一时间只有一台在做，靠每 20 秒续一次租约。以前续租失败一次就停；现在一直试到租约快到期才停，每次最多等 8 秒，并且在到期前 10 秒停下，不会有两台同时做。停机时所有任务都马上结束、交还租约，重启后马上可以再做（1.0 以前只有查询任务和绘图结果的是这样）。

**其他会卡住的地方：**

- 访客的连接很慢时，`/api/status` 的回答发不出去，会一直占着设置的锁；这时只要有一项设置要更新，之后所有请求都得等。现在发送时不占锁；
- 别的服务器改了设置、权限、渠道，每一项各自更新：渠道很多、线路慢时，不再让权限和设置的改动排在后面；
- 渠道被删时还没画完的 Midjourney 任务，以前只标记失败，现在退回额度（见第四十五节）。

**升级与回滚：** 新增一张表 `schema_checks`，启动时自动创建。回滚安全：旧版本不认识这张表，照旧每次都检查；再升级回来时，旧版本改过表就会重新检查。

## 四十八、查使用日志：马上出列表，查很久以前的也不再超时

**以前为什么慢：** 页面要等总数数完才显示列表。按渠道、模型、分组、令牌名或带 `%` 的用户名查时，索引里没有时间，数据库要么把所有人的日志从新到旧一条条翻过去，要么把这个渠道以前的全部日志都读一遍。停用了很久的渠道查 30 秒也查不到，最后提示「查询日志超时」。

**要做的一件事：** 所有服务器都更新以后，再运行一次第四十节的命令。它给七个查日志用的索引各加上时间、编号、类型等几列，重新建一遍（先不带 `--apply`，看要占多少磁盘、大约多久）：

```bash
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api log-index
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api log-index --apply
```

- 每 100 万条日志，数据库刚建好时约多占 200 MB，用久了约 290 MB（命令按这个数算）；建的时候要留出约 480 MB 空余；约 1 分 10 秒，数据库忙或磁盘慢时更久。按命令显示的数字准备磁盘，**空间不够就先扩容**，磁盘写满会让整个数据库停止写入；
- 新索引先在旧的旁边建好，再用一条很短的语句换掉旧的，名字不变。网站照常使用，日志照常写入（实测建的时候写一条日志最多等了 0.5 秒）。一次建一个，锁表的注意事项和第四十节一样；中途断了再运行一次，建好的不会重建；
- 建好后一分钟内，每台服务器的日志页面自己开始用新索引，不用重启；
- 索引个数不变，写日志几乎不变慢：在 300 万条的表上逐条写 2 万条，以前每条 1.8 毫秒，建好后 1.8 到 2.2 毫秒；数据库的重做日志多约 15%；
- 不运行也能用：列表照样先出来，查不到时一段一段往前查，磁盘忙的时候（测过每次读 3 毫秒）也不报错，只是久（下表中间一列）。以前没建过第四十节那三个索引的，这一次一起建；
- 只用 SQLite 或 PostgreSQL 的，命令一样；日志存在 ClickHouse 里的不需要。

**页面上的变化：**

- **列表先出来，总数后到。** 「总计」的位置先显示「正在数…」，数完变成准确条数或「10,000+」。只数约 2 秒，没数完就显示「1,234+」，意思是至少这么多。第一页就显示完时不用数。翻页不等总数，也不重新数；
- **查不完时接着往前查。** 一次请求最多查约 2 秒。还一条都没找到时，页面自动接着往前查，显示已经查到哪一天和进度，可以点「停止」，也可以直接换条件搜索。找到了几条但不满一页时，先显示这几条，写明「这里是某时间之后符合条件的日志，更早的还没有查」，点「继续往前查」接着查。没查完的结果不会显示成「没有记录」；
- **翻页从上一页的最后一条接着来**，翻到第几百页也一样快；看的时候有新日志进来，后面的页不会错位，也不会漏掉。往回翻到第一页时，如果已经过了 10 秒会带上新日志，后面的页就接着新的第一页重新查；直接打开带页码的链接也可以，刷新后按页码重新定位；
- **右上角的统计**单独算，列表不等它。不筛选，或按渠道、模型（包括带 `%` 的）、分组筛选时（几个一起也可以），用提前按小时加好的数，和逐条相加的结果一样。按用户、令牌名筛选时从索引里加，从新到旧一段一段加，最多约 10 秒，没加完就显示「$12.3+　某时间 起」。换了条件、新的还没算出来时，旧的数字变淡；
- 换条件、关掉页面后，上一次的查询最多再跑一两秒就停。每台服务器同时最多 16 个查日志、6 个数总数和算统计，每个用户最多 3 个和 2 个，多的排队，不会占满数据库连接；
- 用户自己的日志页也一样，仍然只能看设置里允许的天数。

| 500 万条日志、查 30 天、每页 100 条（MySQL 8.0，内存只有数据的 1/60，读一次磁盘 0.7 毫秒，到数据库来回 40 毫秒，每次都从空的内存开始）：列表出来的时间 | 以前（要先等总数） | 现在，没运行命令 | 运行命令以后 |
|---|---|---|---|
| 不筛选 | 0.2 秒 | 0.2 秒 | 0.1 秒 |
| 常用的渠道 / 模型 | 0.9 / 1.0 秒 | 0.2 / 0.2 秒 | 0.1 / 0.1 秒 |
| 用得少的渠道 | 13.8 秒 | 1.1 秒 | 0.2 秒 |
| 停用 35 天的渠道、停用的分组（没有结果） | 超时 | 2 秒查约 8 小时，自动往前查 | 0.05 秒 |
| 模型名 `%retired%`（没有结果） | 超时 | 同上 | 0.4 秒 |
| 用户名带 `%`、只有一个人符合 | 超时 | 同上 | 2.7 秒，再查一次不到 1 秒 |
| 只看退款（很少见的类型） | 8.4 秒 | 1.4 秒 | 0.2 秒 |
| 一个渠道的错误 | 10.7 秒 | 0.7 秒 | 0.2 秒 |
| 一个渠道的某个模型 | 5.5 秒 | 12.5 秒，分 6 段 | 0.2 秒 |
| 直接打开第 50 页，用得少的渠道 | 30.7 秒 | — | 0.3 秒 |
| 总数：用得少的渠道 / 退款 | 12.7 / 7.3 秒 | 2 秒，「140+」/「177+」 | 0.1 / 0.05 秒 |
| 统计：一个渠道 / 模型 / 分组 | 25 秒 | 补齐以前的小时后同右 | 0.4 / 0.4 / 0.2 秒 |
| 统计：很多人都用的令牌名 | 26 秒 | 10 秒加不完，显示从什么时候起 | 约 4 秒 |

日志特别多的一个用户再加一个条件、`%` 符合很多人的用户名、两个条件一起的统计，另外测过一次（300 万条日志，其中一个用户占 22%，其他条件同上；统计要等以前的小时补齐）：

| 查 30 天 | 没运行命令 | 运行命令以后 |
|---|---|---|
| 这个用户，加上他早就不用的渠道、模型或令牌（没有结果） | 3.5 秒，分 2 段 | 0.3 秒 |
| 这个用户的退款 | 3.6 秒，分 2 段 | 0.4 秒 |
| 总数：这个用户在一个用得少的渠道 | 2 秒，「1,800+」 | 0.4 秒，准确 |
| 统计：同上 | 3.2 秒，分 2 段 | 0.3 秒 |
| 用户名 `trial%`，100 个账号，都已经 28 天没用过 | 自动往前查，1 分钟查到约 20 天前 | 0.5 秒 |
| 用户名 `%rial%`，同样的账号 | 同上 | 2.5 秒，10 分钟内再查不到 1 秒 |
| 统计：渠道加模型 / 渠道加分组 / 模型加分组 | 0.4 到 0.7 秒 | 0.4 到 0.7 秒 |

日志更多时，「以前」和「没运行命令」两列会跟着变长，最后一列基本不变。同时按两个没有放在一起的条件查（例如渠道加分组），仍然要翻这个渠道的日志，两样都有的很少时会分几段查。

**哪些索引变了：** `idx_logs_channel_id`、`idx_logs_model_name`、`idx_logs_group`、`idx_logs_token_name` 由一列变成「这一列、时间、编号、类型、用户编号、额度」；`idx_logs_username` 一样，只是不用用户编号；`idx_created_at_type` 由「时间、类型」变成「类型、时间、编号、用户编号」；有了用户编号，查一个用户加任何一个条件都不用翻他的全部日志；有了额度，统计不用读日志本身；`index_username_model_name` 以前是「模型、用户名」，已经没有查询用它，改成「模型、渠道、时间、编号、类型」，查一个渠道的某个模型。没有动的：请求 ID 的两个（一个值只有几条日志）；`idx_logs_token_id`（用密钥查自己最近日志的接口按编号排序，正好用它）；`idx_logs_ip`、`idx_logs_user_id` 现在没有查询用得上，但不能删，任何版本启动时发现名字不在都会重新建。新装的网站直接就是新的样子。

**新表 `log_hour_usages`：** 每小时各渠道、模型、分组的消费，由第四十节的后台任务「使用日志汇总」写；启动时自动建表，`log_hours` 多一列 `detailed`。更新后第一次运行会把以前的小时补齐：从新到旧，一次读一天的日志，读多久就歇多久，实测每 100 万条日志约 2 分钟；没补到的小时，统计照旧去读日志。表的大小看每小时有多少种渠道、模型、分组的组合，每小时 500 种时一年约 1.3 GB（连同给两个条件一起查用的两个索引）。想重算某几个小时，还是删掉 `log_hours` 里那几行。

**任务日志、绘图日志：** 查过去一段时间时，不再从最新的任务一条条翻过去；总数最多数到 1 万条，超过显示「10,000+」，约 2 秒没数完就先显示列表；列表最多查 30 秒。

**和旧版本一起运行、回滚：** 旧版本只认索引的名字，启动时不会重建，用新索引也查得更快。更新本身也不会在启动时建这些索引。旧网页连到新服务器、新网页连到旧服务器都能用（连到旧服务器时和以前一样要等总数）。更新途中新旧服务器一起工作时，剩下的部分碰巧由旧服务器回答，网页就只用它给的整页和总和，不会重复显示或多算。回滚不用动数据库：旧版本不认识新表和新列，不受影响。先在旧版本的服务器还在运行时运行命令也没有问题。

**接口：** `GET /api/log/`、`GET /api/log/self` 不带新参数时和以前一样（带总数，最多查 30 秒）。网页用的新参数：

- `fast=1`：约 2 秒内回答，没有 `total`，多了 `next`（下一页或剩下的日志从哪里开始，原样放进参数 `cursor` 接着查；空的表示后面没有了）和 `searched_to`（不是 0 表示时间到了还没查满一页，这个时间之前的还没有查）；`limit` 是这一页还差几条；
- `count=only`：只数总数，返回 `total` 和 `total_capped`（`true` 表示至少这么多）；
- `GET /api/log/stat`、`/api/log/self/stat` 的 `fast=1`：同样带 `next` 和 `searched_to`，`quota` 是这一次加上的那一段。

`GET /api/task`、`/api/task/self`、`/api/mj/`、`/api/mj/self` 多了 `total_capped`，`total` 最多是 10000。

---

## 四十九、调用 IP：看密钥是不是被别人用了

**做什么：** 网站记下每个用户每次调用是从哪个 IP 来的。只有 root 能看到，用户和其他管理员都看不到，也不会有任何提示。用户说「不是我用的」时，可以看他的密钥是不是突然出现在一个新 IP 上，而且花了很多钱。

**在哪里看（都要用 root 账号）：**

- **使用日志：** 每条日志都有 IP，可以按 IP 筛选（完整地址，或者「调用 IP」窗口里那种以 `/64` 结尾的 IPv6）；点 IP 就能看这个用户的全部 IP；
- **用户管理：** 用户的菜单或编辑窗口里的「调用 IP」。可以看最近 7 / 30 / 90 天：每个 IP 用了哪些密钥、多少次、花了多少钱、占总花费多少、第一次和最近一次使用的时间、用的什么客户端，还有多少别的用户也用过这个 IP。**花费最多的 IP 排在最前面**，也可以换成按最近使用排。点 IP 能看还有谁用过；点「查看日志」会在新标签页打开从这个 IP 来的每一条日志。

**怎么判断：** 手机、VPN、云服务器的 IP 本来就会变，IP 多不等于被盗。重点看这样的 IP：花费高（在最前面）、出现得晚、用户自己不认得。找到后让用户删掉那把密钥，重新建一把。次数是 0 的 IP 只查过模型列表、余额或任务，没有真正调用。拿偷来的密钥去试的人常常就是这样，这种新出现的 IP 也要留意。

**更新后要注意：**

- 从更新完开始记，以前的日志没有 IP；
- **两台服务器要一起更新完。** 旧版本不认识「只给 root 看」的标记：一台已更新、另一台还没更新的这几分钟里，用户和管理员在旧的那台上能看到刚记下的 IP；
- 请在网站的隐私政策里写上：为了安全，会记录调用的 IP 地址。

**记在哪里、保留多久：**

| | 存什么 | 保留多久 | 占多少（MySQL 8.0 实测） |
|---|---|---|---|
| 使用日志 `logs` 的 `ip` 列（这一列一直都有，不改表） | 每条消费、错误、审查日志的完整 IP | 和日志一样，清理日志时一起删 | 每条日志约多 80 字节，每 100 万条约 80 MB |
| 新表 `user_ip_usages`（启动时自动建） | 每个用户每天（北京时间）每把密钥每个 IP 一行：次数、错误数、花费、首次和最近使用时间、最后一次的客户端名称 | 默认 90 天，过期的由主节点每天自动删 | 每行约 480 字节。每天有 1000 个用户、每人 2 个 IP 时，一天约 2000 行，90 天约 90 MB |

- 「调用 IP」窗口读的是新表，不翻日志，所以很快（60 万行时一般 10 到 50 毫秒；一个用户有 5000 个 IP 时最多约 0.3 秒）。使用日志按 IP 筛选时，这个 IP 有几千条日志也是马上出结果，有 10 万条时合计要 1 秒左右。关掉「记录消费日志」也照样记；
- **IPv6 按前半段（/64）合并**，因为同一条宽带的后半段每天都在变。日志里是完整的地址；
- 花费是请求结束时扣的数。画图、视频这类任务后来退回或补扣的钱，不会改到这里；
- 一个用户一天用的「密钥 + IP」超过 300 个时（每台服务器分别算），多出来的合计成一行「其他 IP」。这样有人不停换 IP 也占不满数据库。

**对速度的影响：** 每次调用只在内存里加一下数，约 0.002 毫秒，不多查一次数据库。每台服务器每 10 秒把攒下的数合并写入一次，停机和重启前也会写（和用户的扣费分开写，这张表写不进去时不会耽误扣费）。两台服务器一起写，加出来的数是准的。数据库断开时留在内存里，下次再写；如果写到一半断线、不知道有没有写进去，就只补上这个 IP，次数和花费不重复加（可能少算这 10 秒的）。

**设置（用 root 打开「系统设置 → 运维 → 日志维护」，其他管理员看不到这两项）：**

- `UserIpRecordEnabled`：默认开。关掉后新的调用不再记，已经记下的还在，过期照样删；
- `UserIpRecordDays`：新表保留几天，1 到 365，默认 90。改小以后，几分钟内开始删多出来的。日志里的 IP 不受它影响。

**用户自己的「在我的日志里显示 IP」开关**（安全页，原来叫「记录 IP 地址」）照旧：用户自己打开的，他自己和管理员都能在他的日志里看到 IP，和以前一样；没打开的，只有 root 看得到。用户后来再打开，以前网站记下的那些仍然只给 root 看。

**记的是哪个 IP：** 就是服务器认定的客户端 IP（和限流、审计日志用的一样）。只有一种情况不同：这个 IP 是 Cloudflare 自己的，而且请求带着 Cloudflare 的 `CF-Connecting-IP`，这时记的是它里面的真实访客 IP。不经过 Cloudflare 的人伪造这个请求头没有用。Cloudflare 的地址段写在 `common/cloudflare.go` 里（它公布的 2023-09-28 版），以后它加了新的地址段，要在这里补上。限流和审计日志用的 IP 没有变。

**所有人的 IP 都一样，或者是 127.0.0.1、172 开头的，怎么办：** 说明前面的反向代理没有把用户的 IP 传过来。先看记到的都是什么：

```sql
SELECT ip, COUNT(DISTINCT user_id) AS users, SUM(requests) AS requests
FROM user_ip_usages GROUP BY ip ORDER BY users DESC LIMIT 20;
```

1. **nginx** 转发给 new-api 的那一段要有这一行。有几层反向代理时，每一层都要有。改完运行 `nginx -t && nginx -s reload`：

```nginx
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
```

2. **反向代理在另一台机器、用的是公网 IP 时**，要把它的 IP 写进 compose 的 `TRUSTED_PROXIES`，例如 `TRUSTED_PROXIES=127.0.0.1,172.16.0.0/12,203.0.113.10`（填了就只认这些，本机和 docker 的网段也要写上）。不要写 `0.0.0.0/0`：那样任何人都能随便填自己的 IP；
3. **前面有 Cloudflare、记到的却是 Cloudflare 的 IP**（多数是 `104.`、`162.158.`、`172.64.` 到 `172.71.` 开头）：看 nginx 配置里是不是有一行把 `CF-Connecting-IP` 清空或改掉了，删掉它。nginx 默认会原样传过来；
4. 改好以后新的调用就对了，已经记下的不会变。

**删除已经记下的 IP：** 不想再记的话，先在设置里关掉，等 10 秒，再删。

使用日志里的 IP，在任意一台服务器上运行（同一个数据库只用运行一次）。先看有多少，再加上 `--apply` 删掉：

```bash
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api log-ip-clear
docker compose exec -e DEFAULT_LANGUAGE=zh-CN new-api /new-api log-ip-clear --apply
```

只删由网站记下的，不动用户自己打开开关记的，也不动充值日志。它一次改几千条，网站照常使用，每 100 万条日志约半分钟；中途断了，再运行一次会接着删。设置还开着时它不会运行。

「调用 IP」窗口用的新表随时可以删，删了不影响别的。三种数据库写法一样：

```sql
DELETE FROM user_ip_usages WHERE user_id = 123;   -- 只删某个用户的
DELETE FROM user_ip_usages;                       -- 全部删掉
```

已经换回旧版本、没有 `log-ip-clear` 命令时，日志里的 IP 用 SQL 删。一次改一部分，**反复运行，直到显示改了 0 行**：

```sql
-- MySQL
UPDATE logs SET ip = '' WHERE ip <> '' AND other LIKE '%"site_ip":true%' LIMIT 20000;
-- PostgreSQL、SQLite
UPDATE logs SET ip = '' WHERE id IN (SELECT id FROM logs WHERE ip <> '' AND other LIKE '%"site_ip":true%' LIMIT 20000);
```

**回滚：** 旧版本不认识新表，不受影响。但旧版本会把日志里由网站记下的 IP 显示给用户自己和管理员。在意的话，**回滚之前**先关掉设置，等 10 秒，运行上面的 `log-ip-clear --apply`，看到「完成」再换版本。

**接口（只有 root，其他人返回 403；访问令牌要有「用户：查看」权限，而且是 root 的）：**

- `GET /api/user/:id/ips?days=30`：这个用户的 IP，最近使用的在前，加上 `sort=quota` 就是花费最多的在前，最多 500 个；`first_at` 是有记录以来第一次使用的时间，不限于所选的天数；`others` 是「其他 IP」那一行的合计；
- `GET /api/user_ips?ip=…&days=30`：谁用过这个 IP。IPv6 填完整地址或 /64 都可以；
- `GET /api/log/`、`/api/log/export`、`/api/log/stat` 多了参数 `ip`（完整地址，或以 `/64` 结尾的 IPv6 网段）。只对 root 有效，其他人传了不起作用，看到的条数和不传时一样，所以也没法用它猜别人的 IP。

---

## 五十、少收钱、多扣钱和几处安全问题的修复（2027-01）

**更新前后要做的事：**

1. **卖 Stripe 套餐的：** 在 Stripe 后台给 webhook 端点加上 `invoice.paid` 事件。不加的话，套餐自动续费扣了钱，本站收不到通知，用户得不到续期。再检查每个套餐填的 Stripe 价格 ID 是现在在用的那个，套餐时长和 Stripe 价格的周期一致。以前已经漏掉的续费不会自动补；
2. **在后台粘贴过 Waffo Pancake 私钥的：** 旧的访问日志（包括前面 nginx 的日志）里有明文私钥。请在 Pancake 后台换一把私钥，并清理旧日志；
3. **实时语音（Realtime）用计费表达式的：** 看一下表达式里的 `ai`、`ao`（音频）和 `cr`（缓存）。这几个价格以前在实时语音里不起作用，更新后才真正生效，音频的收费会比以前高；
4. **改过「SSRF 防护 → 允许的端口」的：** 更新后按页面上显示的端口生效。以前填 443 实际只放行 80。请确认抓取图片、视频要用的端口都在里面；
5. **自定义 OAuth 设了准入条件的：** 条件里有「大于、小于」时，确认对方真的会返回这个字段。没返回的现在一律拒绝；
6. 多台服务器要一起更新完：新页面的 Pancake 核对请求发到旧服务器会得到 404。

没有新的设置项，不改表结构。

**改了什么：**

| 以前 | 现在 |
|---|---|
| 多密钥渠道（OpenAI/Sora、豆包、Suno 等）的视频、音乐任务，查询进度时把所有密钥连在一起用，约 20 轮后判失败并退款，上游照样收费 | 用提交任务的那把密钥查询和下载。更新前已经提交的补不回来 |
| Stripe 套餐自动续费后，用户被扣了钱却没有续期 | 按账单续一期，记一笔充值记录（订单号是 `in_` 开头的账单号），邀请返佣照算。同一张账单不管通知几次只续一次；不受「每人限购」限制 |
| 没用 Stripe 充过值的用户买套餐时，多传了一个 Stripe 不接受的参数 | 不再传 |
| 停售 Stripe 充值（清空价格 ID）后，Stripe 的所有通知都返回 403 | 只要确认过支付合规、填了 webhook 密钥就处理 |
| 用 Claude 格式（`/v1/messages`）请求百度、Cloudflare、Cohere、Dify、Jina、Mistral、MokaAI、PaLM、腾讯、讯飞、旧版智谱时返回 500「Panic detected」，预扣不退 | 返回正常的错误（写明这个渠道不支持），预扣退回。其他请求处理中途崩溃时也会退 |
| 即梦、智谱、MiniMax、Replicate、Imagen 按次收费时，按要的张数收 | 按实际给出的张数收，一张都没有时报错并退款（即梦的图片编辑接口除外，见下） |
| Vertex 渠道用聊天接口调 Imagen，要 4 张只收 1 张的钱 | 按张数预扣和收费；超过 128 张返回 400 |
| 实时语音按表达式计费时，音频按文字价收 | 按表达式里的音频价收；缓存的音频只按缓存价收一次；上游报的负数或离谱的数量不采信 |
| 清空分组倍率再保存，存成 0，这个分组从此免费 | 留空不能保存；明确填 0（免费分组）仍然可以 |
| 核对 Waffo Pancake 凭据时，私钥放在网址里，写进访问日志；私钥填错到「商户 ID」一栏时写进错误日志 | 放在请求体里；商户 ID 的格式先检查，提示里不带填入的内容 |
| 自定义 OAuth 准入条件「大于某数」，对方没返回这个字段时也放行 | 字段缺失、为空、类型对不上时一律拒绝。年份和日期的文本（`2024` 和 `2023-05-01`）照常可以比较 |
| SSRF 允许的端口和填写的不一致 | 一致，也支持 `8000-9000` 这样的范围，填错时在输入框下提示 |
| 删掉一条渠道亲和规则后，后面的规则带上它的条件，要重启才恢复 | 每条规则只按保存的内容生效 |

**几个细节：**

- **Stripe 套餐的到期时间比已付的周期多 6 小时。** Stripe 在周期结束后约 1 小时才扣下一期的钱，没有这 6 小时用户会断一段。这段时间只能用剩下的额度，不会多给一份。更新前已经买的套餐没有这 6 小时，第一次续费前可能仍断约 1 小时；
- 用户在 Stripe 换了套餐时，按新价格对应的套餐续；找不到对应的套餐就续原来的，日志里写「Stripe 续费的价格不属于任何套餐」。涨过价、老用户还在用旧价格的，看到这条不用处理；
- 续费的订单金额按美元实付金额记（用了优惠券就是优惠后的），其他币种按套餐价格记；
- 在本站作废或删除用户的订阅，不会停掉 Stripe 的扣款，要到 Stripe 后台取消；
- 用户同时有几个会改分组的套餐时，结束一个就换成还在用的那个的分组，全部结束后回到最初的分组（以前可能永远留在高级分组）。续费不会改掉另一个套餐或管理员给他的分组，也不计入「每人限购」；
- 充值金额选项里以前存过小数的（例如 9.9），不再提供给用户，其他金额不变，日志会写出是哪几个；
- 即梦的图片编辑接口把上游的原始回答转给用户，一张图都没有时仍按要的张数收；
- 多密钥渠道的任务会把用到的那把密钥存进 `tasks` 表的 `private_data`（Gemini、Vertex 等渠道以前就这样）。备份这张表要和 `channels` 表一样保密。

**合并上游时保留：**

| 文件 | 保留什么 |
|---|---|
| `model/task.go`（`InitTask`）、`service/task_polling.go`（`updateBatchTasks`） | 多密钥渠道存下提交用的密钥（会定期刷新的插件凭证除外）；成批查询按密钥或凭证账号分批，断点只记密钥的 HMAC，不要改回直接传 `ch.Key` |
| `controller/topup_stripe.go`（`invoicePaid`、`stripeSessionTradeNo`、`createStripeCheckoutSession`）、`controller/subscription_payment_stripe.go`、`controller/payment_webhook_availability.go` | 续费处理；更新到 1.0 以前卖出的套餐，续费靠 `stripeSessionTradeNo` 认出来；`createStripeCheckoutSession` 在订阅模式不传 `customer_creation`；`isStripeWebhookEnabled` 不看价格 ID。上游如果自己加了续费处理，只保留一套，否则同一次扣款会续两次 |
| `model/subscription.go` | `completeSubscriptionOrder`、`createUserSubscriptionTx`、`RenewStripeSubscription`、`FindStripePricePlan`、`quotaResetEnd`（额度重置都要用它，不能改回 `EndTime`）、`passGroupOnTx`、限购跳过来源 `admin` 和 `renewal`。`stripeChargeGrace` 已经算进存好的到期时间，不要改数值 |
| 11 个渠道的 `ConvertClaudeRequest`、`controller/relay.go` 里会 `recover()` 的 defer | 返回错误而不是 `panic`；崩溃时先退预扣再继续 |
| `relay/channel/{gemini,jimeng,zhipu_4v,minimax,replicate,vertex}`、`relay/channel/openai/relay_image.go`、`relay/common/relay_info.go`（`DeliveredImageCount`）、`relay/compatible_handler.go`（`reserveImagenChat`，必须在参数覆盖和插件之后）、`service/billing_session.go`（`buysImages`） | 按实际张数预扣和结算 |
| `service/quota.go`（`BoundRealtimeUsage`、`realtimeSessionQuota`）、`relay/channel/openai/relay_realtime.go` | 边用边扣和最后结算走同一个函数，不要只改一处 |
| `controller/topup_waffo_pancake.go`、`service/waffo_pancake.go`、`setting/payment_waffo_pancake.go`、`router/api-router.go`、`relay/common/relay_utils.go` | catalog 接口是 POST；不返回、不记录 SDK 对凭据的报错原文；访问日志遮盖 `private_key` |
| `oauth/generic.go`（`compareOrdered`） | gt、gte、lt、lte 不要改回 `compareAny` |
| `setting/config/config.go`、`setting/system_setting/fetch_setting.go`（`PortList`）、`setting/operation_setting/payment_setting.go`（`AmountList`）、`model/option.go` | 列表先完整解码再整体替换；旧的数字端口和小数金额的兼容 |
| `web/src/features/system-settings/` 的 `request-limits/ssrf-section.tsx`、`models/group-ratio-*.tsx`、`integrations/{amount-options-visual-editor,payment-settings-section,waffo-pancake-api}` | 对应的页面检查 |

---

## 五十一、详细日志：看一个用户的完整请求和回答；管理员能不能看全站总计

**做什么：** 用户说「我的请求有问题」时，给这一个用户打开「详细日志」。从那一刻起，他的每次请求和收到的回答都完整保存，可以像 Cloudflare AI Gateway 那样看到请求 JSON 和响应 JSON。**默认全部关闭**，没打开的用户什么都不记。

**怎么用（用 root 账号）：**

1. 控制台 → 用户 → 这个用户的操作菜单 →「详细日志」→ 打开开关。几秒内在所有服务器生效，之前的请求补不回来；
2. 让用户再试一次，在同一个窗口里就能看到他的请求，新的在最前面，可以按模型筛选，也可以只看失败的。点开一条：上面是渠道和模型、费用、耗时、输入和输出，下面是请求和响应，都能筛选、折叠、复制。流式回答合并成一个 JSON 显示，也可以切换到「原始事件」；
3. 使用日志里，被记录的请求点开详情，也有「查看请求和响应」；
4. 查完把开关关掉。忘了也看得出来：开着的用户名字旁边有一个图标。

**记什么，不记什么：**

- 聊天、消息、Responses、Gemini、向量、图片、音频、任务、操练场都记，包括被限流、模型不存在、没有渠道的失败请求。实时语音和 GET 请求不记；在认出是哪个用户之前就被拒绝的也不记（密钥无效、过期或额度用完，服务器过载保护）；
- 请求是客户端发来的原文（请求插件改动之前），回答是客户端实际收到的内容；
- 图片、音频、文件不保存，只写一句大小，例如 `[1.2 MB omitted]`（base64 分成很多行的也认得出来，例如邮件格式的每行 76 个字符；每行不到 60 个字符的会当成文字保存）。请求头和网址参数不保存，所以里面没有 API 密钥；
- 请求和回答各最多留 8 MB 文字，超出的截断并标明。

**保存多久、占多少：** 7 天，每个用户只留最新的 2000 条，主节点每分钟清理一次。关掉以后已有的记录还能看到过期为止，也可以点「删除已保存的日志」马上删；删除用户时一起删。实测一次约 3 万 token 的聊天约占 56 KB，2000 条约 110 MB。

**隐私：** 打开后，这个用户的完整对话会存进数据库，也会进数据库备份。用户自己看不出来，所以请在隐私政策里写明「排查问题时可能会查看请求内容」。打开、关闭、删除都写进审计日志，只有 root 看得到。

**对速度的影响：** 回答先发给用户，再在后台保存，用户不用等。存不进去就放弃这一条，请求照常。所有正在记录的请求合计最多占 128 MB 内存。没打开的用户只多查一次内存。

**谁能看（在 用户 → 编辑管理员 → 权限表 里逐个设置）：**

| 权限 | 管理员、副管理员默认 | 作用 |
|---|---|---|
| 详细日志：查看（`request_detail:read`） | 能看 | 能看普通用户的记录，看不到其他管理员和 root 的。取消后完全看不到这个功能。打开、关闭和删除始终只有 root 能做 |
| 全站用量总计：查看（`log_totals:read`） | **看不到** | 使用日志上方全部用户的用量、RPM、TPM，数据看板里全部用户的数据，以及每个渠道、用户和模型用了多少（见下面的表） |

没有「全站用量总计」的管理员：使用日志照常能查，只是上方没有总计（切到「仅自己」时显示自己的）；数据看板只有他自己的数据，没有「用户统计」。接口也一样返回 403：`GET /api/log/stat`、`/api/data/`、`/api/data/users`、`/api/data/flow`，用访问令牌调用也不行。**有管理员的脚本在用这几个接口的，先给他勾上。**

**能加出总数的其他数字，他们也看不到。** 接口里直接没有这些字段（不是 0），页面上也不显示；root 和有这个权限的管理员一切照旧：

| 在哪里 | 看不到 | 照旧能看 |
|---|---|---|
| 渠道（列表、搜索、详情、按标签、保存后的回答） | 已使用 `used_quota`；限额已用 `used_quota`、`used_count`、`current_used`、`current_used_count` | 上游的剩余额度，限额是多少，是否已达上限 |
| 渠道的「免费KEY 用量」 | 每个 KEY 已用的次数和 Token（`rpm_used`、`tpm_used`、`rpd_used`） | 限额，为什么暂停、到什么时候 |
| 渠道的 vLLM / SGLang 状态 | 服务器的累计计数（名字以 `_total`、`_sum`、`_count` 结尾的和 `raw_metrics`），以及由它算出的平均值和速率 | 当前负载、版本、模型 |
| 用户（列表、搜索、详情，使用日志里点用户名） | 别人的已用额度 `used_quota` 和请求次数 `request_count` | 剩余额度，他自己的已用额度和请求次数 |
| 导出全部用户的使用日志（`GET /api/log/export`） | 费用和 Token 各列；接口里还去掉 `other` 里的价格和用量，以及「详情」里带金额的那几句 | 其他各列。用户名筛选正好填一个用户（不带 `%`）时，和以前一样完整 |
| 模型 →「模型广场排序」 | 每个模型的请求数和 Token 数 | 排名（接口是 `requests_rank`、`tokens_rank`） |
| 退款概况里「退款最多的用户」 | 已用额度和退款占它的百分比（`used_before_refunds`） | 退款的条数和金额 |
| 系统设置 → 性能 | 磁盘命中、内存命中（每个请求算一次，等于请求总数） | 其余 |
| 模型审计的接口 | 审计账号的 `used_quota`；`GET /api/fingerprints/admin/passive/summary` 和 `passive/runtime` 返回 403（网页没用到） | 其余 |

**不受这个权限管的：**

- 使用日志、绘图、任务的列表，和详细日志：每条照旧带费用，排查问题要用。所以一页一页地加，或者一个用户一个用户地导出，还是能算出总数，只是费事；
- 充值、订阅（包括订阅已用多少）、退款金额、邀请：归「充值与订阅管理」；
- 上游账号自己的额度（余额、Codex 和 NovelAI 的已用百分比）；性能指标和模型状态只有延迟、速度和成功率，没有次数；
- 排行榜（`/api/rankings`）要么所有人（或所有登录用户）都能看，要么谁都不能看，root 也一样，没有「只有管理员能看」。**它默认对所有人公开，上面有各模型的 Token 数，加起来就是全站的。** 不想让人看到，在「顶部导航」设置里关掉「排行榜」。

**更新时：**

- 自动建两张新表 `request_detail_users`、`request_details`，不改别的表；`casbin_rule` 里 `role:admin` 多一行（共 18 行），root 单独调过的权限不变；
- 先更新主节点，所有服务器都更新完再打开开关：旧版本不会记录，也还会给管理员看总计；
- 更新时还开着旧页面、又没有「全站用量总计」的管理员，看板会显示「--」，用户页可能打不开，刷新就好；
- 有管理员的脚本在读渠道或用户的 `used_quota`、`request_count` 的，也要先给他勾上「全站用量总计」；
- MySQL 5.7 的 `max_allowed_packet` 默认 4 MB，特别大的请求可能存不进去，只会少一条记录；
- 回滚：旧版本不认识这两张表，留着即可。

**排查：** 服务器日志里搜「详细日志：」，会写明哪次请求没有记录和原因。

**接口（前四个要「详细日志：查看」，后两个只有 root）：** `GET /api/request_details/users`（开了谁、各有多少条）、`GET /api/request_details?user_id=…`（列表，不含内容）、`GET /api/request_details/:id`、`GET /api/request_details/by_request/:request_id`（一条的完整内容）、`PUT /api/request_details/users/:id`（`{"enabled":true}`）、`DELETE /api/request_details/users/:id/records`。

**合并上游时保留：**

| 文件 | 保留什么 |
|---|---|
| `middleware/auth.go`（`countApiCall`） | 在这里开始和结束记录，并由它执行后面的处理。上游新增不经过它的 API 入口时，那条入口不会被记录 |
| `relay/responses_websocket.go`（`toClient`、`noteLastEvent`） | 发给客户端的每个事件都要经过这里；正式处理前的 `CleanupBodyStorage` 不能丢 |
| `model/log.go`、`model/log_other.go`（`AdminLogFormat`） | 它代替了 `FormatAdminLogs` 和 `FormatOpsLogs`。新的日志查询和导出必须经过它，否则标记会漏给没有权限的人 |
| `model/user.go` 删除用户的两个函数 | 同一个事务里关掉开关，最后删记录 |
| `router/api-router.go`、`middleware/access_token_routes.go`、`service/access_token_scope.go` | 四个总计接口用 `AdminPermissionAuth(authz.LogTotalsRead)`，不要被上游的 `AdminAuth()` 覆盖 |
| `controller/log.go`（`canSeeSiteTotals`、`exportLogs`）、`controller/channel.go`（`channelResponse`）、`controller/channel_quota_limit.go`、`controller/user.go`（`adminUserViews`）、`controller/pricing.go`（`modelSquareUsage`）、`controller/channel_inference.go`、`controller/gemini_free_key_usage.go`、`controller/performance.go`、`controller/empty_refund.go`、`controller/fingerprint.go` | 渠道、用户、模型用了多少，只在 `canSeeSiteTotals` 时写进回答：外层的指针字段（`omitempty`）盖住 `model.Channel`、`model.User` 里的同名字段。上游新增的返回渠道或用户的接口，要经过 `channelForReader`、`adminUserViews`；新增的用量合计也要这样处理 |
| `model/log_other.go`（`WithoutUsage`）、`model/log.go`（`OneUser`） | 不带费用的导出。`other` 里只留名单上的键，上游新增的价格、用量键不会漏出去；`admin_info` 里新增带金额的键，要加进 `logAdminInfoUsageKeys` |
| `web/src/lib/admin-permissions.ts`（`canSeeSiteTotals`）、`web/src/features/dashboard/`、`web/src/routes/_authenticated/dashboard/$section.tsx`、`web/src/features/usage-logs/` | 上游用「是不是管理员」决定看全部还是看自己，这里都换成了 `canSeeSiteTotals`，不要改回去 |
| 新文件 `model/request_detail.go`、`service/request_detail.go`、`service/request_detail_text.go`、`controller/request_detail.go`、`service/authz/resources_log.go`、`web/src/features/request-details/` | 上游没有，不会冲突 |

---

## 五十二、升级到 1.0 正式版（2027-01）

合并了官方的 1.0 正式版（`v1.0.0`），原来的定制功能都还在。数据库会在启动时自动加 5 列、加长 1 列，不用手动操作。用户不用做任何事。这次没有多记录用户的信息，隐私政策不用改。

**更新之前（按重要程度排，只做和你有关的）：**

1. **收 Stripe 充值的，先核对单价，填错了就收不了钱。** 打开「系统设置 → 计费与支付 → 支付网关」，「Stripe 网关」里的「单价（本地货币 / USD）」必须等于 Stripe 后台那个价格（就是「Stripe 产品价格 ID」填的那个）的金额，币种也按那个价格的算：Stripe 里是 1 美元就填 1，是 8 港币就填 8。没改过的话，这里是 8。以前它只用来显示，填错也能收款；现在下单时会核对，不一致就提示「拉起支付失败」；
2. **收 Stripe 的，看一遍折扣和倍率，它们现在真的会影响收款。** 以前 Stripe 一直按原价收，现在按页面上显示的金额收（下面的「份」就是用户填的充值数量）：

   | 设置 | 以前 | 现在 |
   |---|---|---|
   | 「充值金额折扣」，例如 100 打 0.88 | 页面显示打折，实际按 100 份收 | 收 88 份的钱，到账 100 份 |
   | 分组的「充值倍率」（计费与支付 → 分组定价），例如 1.2 | 充 100 份：收 100 份的钱，到账 120 份 | 收 120 份的钱，到账 120 份 |
   | 「充值活动」里的折扣（第三十一节） | 对 Stripe 不起作用 | 起作用。不想给 Stripe 用户的，先关掉 |

   没有折扣、倍率是 1 或没填的，收款和以前一样。易支付、Waffo 和 Waffo Pancake 不变。**用 Stripe 收款的分组，充值倍率建议填 1，优惠用折扣做：** Stripe 到账的也是乘过倍率的数量，例如倍率 0.8、用户填 100，收 80 份的钱，到账也是 80 份，但钱包页显示的是他填的 100；其他支付方式只有收款乘倍率，到账是 100；
3. **Stripe 用受限密钥（`rk_` 开头）的，** 在 Stripe 后台给它加上读取 Prices 的权限。不加的话，有折扣、有倍率、或者金额不是整数份的充值会失败，普通的整数充值不受影响；
4. **有几台服务器的，要一起更新完。** 先在每一台上运行 `docker compose pull`，都下载好了，再马上在每一台上运行 `docker compose up -d`，设了 `NODE_TYPE=slave` 的放在后面。只更新了一部分的那段时间里：
   - 新服务器开的 Stripe 付款，通知如果发到旧服务器，会被当成已经处理，**用户付了钱却不到账**（怎么补见下面）；
   - 在新网页里保存价格或删除东西，请求发到旧服务器会失败（404），等全部更新完再操作；
5. 照常先备份数据库（第二节第 1 步），记下现在用的镜像编号（第四节）。停机的设置不用改，第四十四节的 60 秒和 30 秒仍然够用，官方说明里写的 3 分钟不用照抄。跳过了前面几个版本的，第四十九、五十、五十一节里更新前后要做的事也要做；
6. **易支付用 RSA 签名的：** 以前是用户的浏览器去易支付下单，现在由你的服务器直接下单。先确认服务器能打开易支付的地址（在服务器上运行 `curl -I <支付地址>`）。用 MD5 签名的不变；
7. 从官方版或别的站点直接导入过渠道数据、里面有 OpenCode 渠道的：本站的 OpenCode 编号是 65（官方是 64，本站的 64 已经是 NovelAI），导入时要把 64 改成 65。本站已有的 NovelAI 渠道不受影响。

**更新之后：**

1. **收 Stripe 的：** 自己点一次充值，能打开 Stripe 的付款页就对了，不用真的付。提示「拉起支付失败」时，在服务器日志里找「Stripe 创建 Checkout Session 失败」。那一行写着 `subtotal differs` 或 `price differs` 的，是上面第 1 条的单价没填对；
2. **有几台服务器、又收 Stripe 的：** 在 Stripe 后台核对更新那几分钟里的付款。没到账的，在 Stripe 后台把那条通知重新发送一次，就会到账。发不了的：充值在「钱包 → 订单历史」里点「补单」，套餐用「分配给用户」开通（第三十八节）。同一笔只用一种办法，套餐两种都做会多给一份；
3. **卖视频、图片这类任务模型的：** 打开「系统设置 → 计费与支付 → 模型定价」，看有没有提示没设价格、或者价格不能用的模型。同一个模型由几个插件提供时，现在按实际处理请求的那一个收费；
4. **在「工具价格」里给联网搜索、自定义工具设过价格的：** 有些请求在 Chat 和 Responses 两种格式之间转换，以前漏收了这笔钱，现在会收。抽几条使用日志看看是不是想收这么多。

**收费和充值的变化：**

- **回答到一半上游报错：** Claude、AWS Bedrock 和 Gemini 渠道以前整笔退款，现在按已经发给用户的部分扣费；一个字都没输出的仍然全部退还。OpenAI 类型渠道一开头就报错的，现在退款并换渠道重试（见第七节）；
- **DeepSeek 自带的价格，** 在中国法定节假日按闲时价收，和 DeepSeek 官方一样。你自己保存过 DeepSeek 计费表达式的不会自动变，想要这个效果，就在高峰时段的条件后面加上 `&& !holiday("CN")`；
- **Gemini 原生格式出图、价格按张数（`image_count`）算的，** 现在按实际给出的成品图张数收。按次的固定价格不变；
- 语音转写模型 `qwen-audio-3.0-asr-flash` 和 `qwen-audio-3.0-asr-flash-filetrans` 有了自带价格，每秒 0.000035 美元。要卖它们的话，看看是不是想收这么多；
- **余额不足的提醒：** 按扣费后的真实余额判断，每次跌破提醒线只提醒一次，充回到线上以后再跌破才再提醒。余额本来就低于提醒线、又开着提醒的用户，更新后第一次用余额付费时会各收到一次，所以当天的提醒邮件可能多一些；
- 额度用 Tokens 显示的站点：充多少 token 就到账多少，以前不满一份的零头会丢掉。这种显示下，Stripe 以前填多少都被拒绝，现在能用了；
- Stripe 的新订单号以 `stripe_` 开头。更新前已经打开、更新后才付款的订单，和以前卖出的套餐的自动续费，都照常处理；
- 没有确认支付合规、或者易支付的支付方式列表是空的时候，易支付的套餐付款通知也会被拒绝（充值一直是这样）。要停用易支付，先等正在付款的订单付完。

**用户会看到的变化：**

- 两步验证的 6 位验证码只能用一次，注册和找回密码的提示也变了，见第十九节。有人说收不到注册验证码，先查这个邮箱是不是已经有账号；
- 使用日志里的首字时间会比以前长一些：现在从第一段真正的文字开始算，以前连空的开头也算。不是变慢了；
- 连不上上游或数据库出错时，提示只说「网络连接失败或服务器未响应」「数据库出错，请联系管理员」，不再带出地址、端口和原文。root 在网页上看到的也一样，要看具体原因请查服务器日志（见第四十四节的表格下面）；
- 请求里的图片数据是坏的，现在返回 400，以前是 500，所以不会再换渠道重试；
- 模型广场按价格排序时，「全部分组」按乘过分组倍率的价格排，顺序可能和以前不同；某个分组没有价格时显示「暂无可用报价」。

**管理员会看到的变化：**

- **手动测试任务插件提供的生图模型，会真的生成一张图，上游会收费**，本站不扣用户的钱，模型广场的「立即检测」也一样（见第三十节）。绑定任务插件的渠道，定期检查时不会这样做。不能测试的模型显示「已跳过」，不再算失败；
- 上游在回答过程中发来的错误，不再按里面的文字（例如余额不足）自动禁用渠道，只写进日志。连接时就报错的（密钥无效、余额不足等）照旧会自动禁用；Gemini 和 Claude 渠道一开头就报错的，也照旧；
- 多密钥渠道的密钥列表只显示每个密钥的前 4 个字符，很短的密钥只显示 `****`；
- 被你取消了「编辑敏感渠道设置」的管理员，看不到渠道的代理、系统提示词和各种覆盖（见第二十八节）；
- 视频、图片等任务的使用日志里，管理员能看到用的是哪一份价格；
- 开着模型真伪审计的（默认关）：首字时间的算法变了，更新后头 8 天左右可能误报，并触发要花钱的复核审计，怎么避免见第二十五节的「被动统计」。

**值得知道的新功能：**

| 功能 | 在哪里 | 做什么 |
|---|---|---|
| 无输出失败不扣费 | 编辑渠道 →「快捷选项」。每个渠道单独开，默认关 | 对话请求中途失败、一个字都没输出时不扣费；上游连一条数据都没发的，还会换别的渠道重试。没扣费的不会再出现在「空回退款」里，不会退两次。**上游失败也照样收你钱的渠道不要开**，这笔钱由你承担。不管开没开，这类请求在使用日志里都标成「无输出失败」 |
| 恢复检测间隔 | 系统设置 → 请求策略 → 渠道健康 | 检查正在用的渠道、恢复被自动禁用的渠道，可以分别设间隔，例如一小时检查一次、五分钟试一次恢复。`0` 是用同一个间隔，和以前一样。「系统信息」的「系统任务」里写明每个渠道为什么没有恢复。测试期间被人手动禁用的渠道，不会再被自动启用 |
| OpenCode 渠道 | 创建渠道时选 | 接入 OpenCode 的模型服务 |
| 按节假日定价 | 模型定价的计费表达式里写 `holiday("CN")`，可视化编辑器里选「中国法定节假日」 | 现在有 2026 和 2027 年的假期，其他年份当作没有节假日，日志会提示一次。以后的年份随更新带来 |
| 新的视频、图片模型 | 自带的任务插件（阿里、豆包、Google、Vidu） | 例如 Seedance 2.5 Flash、2.6、2.6 Flash，Seedream 5.5，qwen-image-3.5，happywan 视频。先配好价格再开放。你在后台上传过同名插件的，仍然用你上传的那一版 |
| Claude 提示词缓存键 | 编辑渠道 → 覆盖规则 →「字段同步」里的预设 | Claude Code 这类 Claude 格式的客户端用 OpenAI 类型的渠道时，让同一个会话更容易命中缓存。默认不开 |
| 令牌分组「跟随用户」 | 用户创建、编辑令牌时 | 令牌的分组随用户的分组变。以前选了具体分组就改不回来 |
| AstrLink | 用户的令牌右边的「⋯」菜单 | 一键把本站地址和密钥导入用户电脑上的 AstrLink 客户端，所有用户都能看到 |
| 控制台能在更多 CDN 后面用 | 不用设置 | 有些 CDN 不让 DELETE、PATCH 请求通过，以前保存价格、删除东西会失败。自己写的脚本不用改，原来的接口都在 |

**回滚：** 可以直接换回上一个定制版本（第四节），旧版本能正常启动。新加的 4 列（`top_ups` 的 `credit_quota`、`fractional_units`、`checkout_money` 和 `two_fas` 的 `last_used_step`）它不认识，也不会改，留着就好。回滚之前先看这几条：

1. **新版本开的 Stripe 付款，旧版本认不出来**，付了钱不到账。选没人付款的时候回滚，回滚后在 Stripe 后台核对一遍，没到账的充值用「补单」，套餐用「分配给用户」；
2. **新版本期间卖出的 Stripe 套餐，在旧版本上自动续费时，扣了钱却不续期。** 要长期留在旧版本的，先记下是哪些用户，到期时手动分配：

   ```sql
   SELECT trade_no, user_id, plan_id, FROM_UNIXTIME(create_time) FROM subscription_orders
   WHERE trade_no LIKE 'stripe\_%' AND status = 'success';
   ```

3. 计费表达式里写了 `holiday("CN")` 的，先去掉，否则这些模型在旧版本上算不出价格，不能用；
4. OpenCode 渠道先停用，旧版本不认识它；
5. 额度用 Tokens 显示的，等没付款的订单付完再回滚：不是整数份的订单，旧版本不会入账。

回滚以后，Stripe 又按原价收款，「无输出失败不扣费」不再起作用。

**计划弃用的环境变量：** 官方打算以后去掉下面这些。现在仍然照原来的方式起作用，设了的话，启动日志里会有「环境变量 … 计划弃用」。有空时先在后台设好并保存，再从每台服务器的 compose 里删掉，运行 `docker compose up -d`。

| 变量 | 改到后台哪里 |
|---|---|
| `CHANNEL_TEST_FREQUENCY`、`CHANNEL_TEST_ENABLED` | 系统设置 → 请求策略 → 渠道健康。变量还在的时候以变量为准，页面会提示「旧版环境变量覆盖了后台设置」 |
| `SMTP_STARTTLS_ENABLE`、`SMTP_STARTTLS_ENABLED`、`SMTP_INSECURE_SKIP_VERIFY`、`SMTP_TLS_INSECURE_SKIP_VERIFY` | 系统设置 → 运维 → 邮件与通知。后台保存过的，以后台为准 |
| `TASK_PLUGIN_ENABLED` | 「任务插件」页面最上面的总开关。后台保存过的，以后台为准 |
| `GEMINI_SAFETY_SETTING` | 系统设置 → 模型 → Gemini →「安全设置」。这个变量早就不起作用了，直接删 |

另外多了三个可选的变量：`PLUGIN_CONCURRENCY`、`PLUGIN_MAX_PARKED`、`PLUGIN_IDLE_POOL_SIZE`（插件同时能运行多少）。不设就按 CPU 核数自动决定，一般不用管。

**剩余问题的修复（和 1.0 一起更新）：** 这次还修了通读代码时发现、之前没处理的问题。下面是你或用户会注意到的，其余的不影响使用。

**价格和退款：**

- `gpt-3.5-turbo` 和 `gpt-3.5-turbo-0125` 没有手动设过输出倍率的，输出价从输入价的 2 倍改成 3 倍（OpenAI 的官方价）；`-0613`、`-instruct`、`-16k` 从 2 倍改成 4/3 倍。想保持原来的价格，在模型定价里自己填一个输出倍率；
- **Midjourney：** 多密钥渠道以前查不到绘图进度，一直停在「进行中」，现在能查到了；上游已经查不到、提交超过 1 小时的绘图判为超时并退款。**更新后的第一轮查询会把以前卡住的旧任务一起退掉**，积压多的站点会一次出现很多退款记录，这是正常的；
- 视频 remix（`POST /v1/videos/编号/remix`）能用了，按原视频的时长和分辨率收费。只有 Sora 有这个功能，其他的返回 400；
- Cohere 渠道以前只把最后一句话发给模型，现在会带上之前的对话，所以输入 token 会变多；
- 开着「启用速率限制」的站点，从 `/v1/tasks/插件名` 提交的任务和 remix 现在也计入限流。

**渠道和模型：**

- 用 Codex 这类 Responses 格式的客户端时：上游一开头就报错的，现在会退款并换渠道，以前直接把错误给用户；渠道开了「隐藏上游余额不足报错」的，回答过程中的余额错误也会隐藏；
- 参数覆盖里的 `operations` 漏写 `mode` 或条件写错时，保存会提示是第几条。以前已经存着的，和原来一样不生效，渠道照常用，服务器日志里有一行「有渠道的参数覆盖里 operations 读不懂」；
- 多密钥渠道的密钥全部被禁用时，请求换到别的渠道，这个渠道自动停用；
- 批量编辑、编辑标签只提交改过的内容，不会再把别的渠道的模型列表改成一样；
- 清空「Chat Completions 转 Responses」策略后马上生效，不用重启；
- `GET /v1/models/模型名` 查不能用的模型返回 404，以前返回 200；
- 名字超过 64 个字符的模型，开始出现在看板和排行榜里。

**用户能感觉到的：**

- 操练场的流式回答不再丢字（例如「哈哈哈」变成「哈」）；
- 付款页被浏览器拦截新窗口时，直接在当前页打开；
- 改密码后，同一个浏览器的其他标签页不会被退出登录；
- 注册验证码在重启后、或请求到了另一台服务器时仍然有效。更新那一刻已经发出、还没用的要重新获取；
- 两步验证码晚输入一秒仍然要等下一个，但不再算猜错，不会因此锁定。请确认服务器和手机的时间是自动同步的，差 30 秒以上会一直提示验证码不对。

**自己写的脚本：** 用访问令牌改渠道密钥、API 地址或各种覆盖的，令牌要加上「编辑敏感渠道设置」（`channel:sensitive_write`）范围，以前只有 `channel:write` 也能改。

**表结构：** `midjourneys` 多一列 `channel_key`（多密钥渠道记下提交用的密钥，备份要和 `channels` 表一样保密）；`quota_data` 的模型名从 64 个字符加长到 255 个，MySQL 上如果日志提示没有加长成功，按日志里给的那一句在人少的时候手动执行，不执行也不影响其他功能。回滚时都不用管。

---

## 五十三、聊天模型收到向量（Embedding）请求时直接拒绝，不收费

**为什么：** 有些聊天软件（例如「小手机」这类角色扮演客户端）有「向量记忆」功能：每次聊天前，先把用户刚说的话发去生成向量，用来查找以前的记忆。用户常常在向量模型那里填了聊天模型，例如按次收费的 Gemini。上游把它当成一句普通的话来回答，于是**每说一句话收两次钱**，而记忆功能拿不到向量，其实没有起作用。

**现在：** 返回 400，不收费，用户在客户端里看到：

> … 是聊天模型，不能生成向量（Embedding）。请在客户端的向量或记忆设置里换成向量模型，或者关闭这个功能。本次请求没有扣费。

分两道检查：

1. **发送之前看模型名：** 名字里有 `gemini-`、`claude-`、`gpt-3.5`、`gpt-4`、`gpt-5`、`gpt-6`、`chatgpt-` 或 `grok-`（大小写和前后缀不限，例如 `[按次]gemini-3.8-flash`），又没有 `embed` 的，直接拒绝。不会发给上游，你也不花钱；
2. **名字看不出来的，看上游的回答：** 要的是向量，回来的却是聊天内容，就报错并把预扣的额度退给用户，也不换渠道重试。这种情况上游可能已经收了你的钱，可以把这个模型从用户能用的分组里拿掉，或者改一个带上面这些字的名字。

管的接口：`/v1/embeddings`，和 Gemini 原生的 `:embedContent`、`:batchEmbedContents`。没有开关，更新后就生效，不改表结构。

**不受影响的：** 真正的向量模型（例如 `text-embedding-3-small`、`gemini-embedding-001`、`bge-m3`）；高级自定义、vLLM、SGLang 渠道不看模型名，只做第 2 道检查；任务插件渠道由插件自己决定，两道都不做。

**名字像聊天模型、其实能生成向量的：** 在「模型」页编辑它，在「端点配置」里加上 `embeddings`，就不会被第 1 道检查拦住。

**用户问起时怎么回答：** 在客户端设置里找「向量」「记忆」或「Embedding」，关掉，或者换成本站的向量模型。

**拦不到的：** 客户端用 `/v1/responses` 或 `/v1/chat/completions` 多发的请求。这两个本来就是聊天接口，多发一次就是一次真实的对话，照常收费。可以在详细日志（第五十一节）里看「路径」区分。

---

## 五十四、改价立刻生效：改价前没付款的旧订单，按付款时的价格到账

**以前的漏洞：** 下单时价格就定在订单上，而订单没有有效期。用户在 0.88 的时候点过支付、没付款，过几个小时甚至几天再付，仍然付 0.88、到账给足，即使价格早就改成了 1。活动也一样：活动结束后才付款，优惠照给。有人可以趁低价多下几张订单，以后慢慢付。

**现在：**

- 订单的价格只保留几分钟，**默认 5 分钟**。在系统设置 → 计费与支付 → 支付网关 → 常规里改：「未付款订单保留价格的时间（分钟）」（`payment_setting.order_price_minutes`），0 到 43200。**填 0 表示改价后立即对所有未付款的订单生效**；
- 在这个时间内付款的，按下单时的价格到账，和页面上说的一样；
- 超过这个时间才付款的，按**付款时**的价格算：

| 付款时 | 到账 |
|---|---|
| 价格没变，或者降了 | 和下单时一样 |
| 涨价了（价格、充值分组倍率、「充值金额折扣」改了，或者折扣活动结束了） | 按实付的钱折算。例如下单 100、付了 88，现在单价 1，到账 88 |
| 赠送活动结束了 | 只到账充值数量，不送；赠送改少了的，按现在的送；同时又涨价、只到账一部分的，赠送按同样比例减少 |
| 下单时带赠送、赠送还在进行，但涨价了 | 按没打折的现价折算，赠送同比例减少；赠送和折扣本来就不能一起用 |
| 下单时用的折扣还在进行，但涨价了 | 按现在的单价打这个折扣，再折算；「每人限一次」的照样算用过 |

- 用户的钱不会白付，也不用你退款。订单上记录的是实际到账的数量，累计充值、分组准入、邀请返利都按它算；
- 充值日志写明「付款前价格已上调，按付款时的价格到账：下单 …，到账 …」，订单历史里活动显示「未生效：付款太晚」。服务器日志有一行 `充值订单付款太晚，按当前价格到账`；
- 付款确认框提前告诉用户：「请在 5 分钟内付款。超时付款时如果已经涨价或活动已结束，到账额度按付款时的价格计算。」

**用户页面上的旧价格：** 下单时服务器一直是按当前价格算的，页面停着没刷新也不会按旧价格收钱。现在切回钱包页会自动刷新价格；页面上还是旧金额就点「确认付款」的，不会下单，而是显示新金额让用户再确认一次。

**适用于：** 易支付、Stripe、Waffo、Waffo Pancake 的充值。**不适用：** Creem（商品价格在 Creem 那边定）、订阅套餐（价格按下单时的，额度、时长和分组按付款时套餐里的设置，而且易支付的旧订单没有有效期。要同时涨价和加额度时，请新建一个套餐，把旧套餐禁用，不要直接改旧套餐）、管理员「补单」（以下单时的价格为准，点之前请自己看一下下单时间和金额）。

**要知道的：**

- 付款时间按收到支付平台通知的时间算（Stripe 按它记录的付款时间）。平时通知是几秒内到的。易支付的通知晚到时，会先向易支付查真正的付款时间，按那个时间算（第五十五节）；查不到时，以及 Waffo、Waffo Pancake，按收到通知的时间算，这期间涨了价的会少到账，在用户管理里补上差额；
- Stripe 的银行转账这类几天后才到账的付款，看用户在 Stripe 页面确认的那一刻：当时没涨价、优惠还在的，之后再怎么改都按下单时的到账；
- 换了收款币种（Waffo 的币种，或 Stripe 价格的币种）时，Waffo 的旧订单按下单时的数量到账；Stripe 换币种前下的单，请自己核对；
- 别的「每人限一次」折扣不会用在没带它下单的旧订单上；新开的赠送活动也不影响旧订单；
- 改价后，正在付款的用户在保留时间内仍按原价，这是正常的。不想留这几分钟就填 0，但要准备好回答「为什么付了 88 只到账 88，不是 100」。

**查以前有没有人用旧订单付款**（MySQL，只查不改）。把 `2027-01-01 12:00:00` 换成你改价的北京时间；查出来的 `placed`（下单）、`paid`（付款）也是北京时间，和数据库的时区无关：

```sql
SELECT id, user_id, amount, money, ROUND(money / amount, 4) AS unit_price,
       DATE_ADD('1970-01-01 08:00:00', INTERVAL create_time SECOND) AS placed,
       DATE_ADD('1970-01-01 08:00:00', INTERVAL complete_time SECOND) AS paid
FROM top_ups,
     (SELECT TIMESTAMPDIFF(SECOND, '1970-01-01 08:00:00', '2027-01-01 12:00:00') AS changed) c
WHERE status = 'success' AND amount > 0 AND payment_provider = 'epay'
  AND create_time < changed AND complete_time > changed
ORDER BY complete_time;
```

**升级与回滚：** 不改表结构。升级后马上生效，升级前就下好、还没付款的旧订单也按新规则处理。回滚到旧版本后，旧订单又会按下单时的价格到账。

## 五十五、易支付通知丢了也能自动到账：自动查单

**以前的问题：** 用户付款后，要等易支付通知你的服务器，才会到账。彩虹易支付的通知最多重试 5 次（约 1 分钟、3 分钟、20 分钟、1 小时、2 小时后），还要靠它自己的定时任务。你的服务器或网络波动时，几次都没送到，用户就一直不到账，只能去易支付后台点「补单」。

**现在：** 付款结果有三条互相独立的路，任何一条通了就到账，而且只到账一次：

1. **易支付通知**（和以前一样）：易支付的服务器访问 `/api/user/epay/notify`；
2. **用户跳回来：** 用户付完款，易支付让他的浏览器跳回 `/api/user/epay/return`，带着和通知一样的、签过名的付款结果。验证签名后立刻到账，再转到使用日志页。易支付的服务器访问不了你的服务器时也能用。订阅套餐以前就有这条路；
3. **自动查单：** 服务器自己定时问易支付「这单付了吗」，已付款的自动到账，充值和订阅套餐都适用。用户付完款直接关掉页面也没关系。

自动查单的规则：

- 下单 30 秒后还没到账的开始查，之后越查越慢：距离上次查询的时间，是那时订单年龄的一半（最少 30 秒）。例如下单 2 分钟时查过，下一次在 3 分钟时；下单 1 小时时查过，下一次在 1.5 小时时。**查 3 天**，之后不再查，需要时在易支付后台点「补单」；
- 服务器停机期间付的款，重新启动后很快就会补上；易支付暂时连不上时不算查过，恢复后最多几分钟就接着查；
- 只有易支付返回「已支付」（`status` 为 1）、订单号和商户 ID 对得上、金额不少于订单金额的才到账。已退款（包括部分退款）、冻结、预授权的都不到账。下单超过 5 分钟才收到的通知和跳转，也会先问一次易支付，已退款或冻结的不到账（用户重新打开付款后的旧页面也没用）；
- 通知和查单同时到，也只到账一次（数据库行锁）；
- **按真正的付款时间算价格：** 易支付会返回付款时间。用户按时付了款、但到账晚了，即使这期间涨了价，也按下单时的价格到账。你手动点「补单」时也一样。

**设置：** 系统设置 → 计费与支付 → 支付网关 → Epay → 「自动查询未到账的订单」（`payment_setting.epay_auto_check`），默认打开。

**怎么看有没有在工作：** 系统信息 → 系统任务，类型是「易支付查单」，详情里写着查了几单、补到账几单，失败时写着原因。没有该查的订单时不会产生任务；一单都查不了时，下一次会隔久一点再试，最多隔 5 分钟。服务器日志里补到账的有一行 `易支付订单 … 已付款但没收到通知，现已自动到账`。

| 任务里的错误 | 原因和处理 |
|---|---|
| `the Epay endpoint must use https` | Epay 端点是 http 的。查单要把商户密钥放在网址里，明文传输会泄露密钥，别人就能伪造到账通知，所以不查。给易支付网站加上 https，再把 Epay 端点改成 https。同一台机器或内网地址可以用 http；用 RSA 签名的不受影响 |
| `epay answered the query with HTTP 403`（或 5xx） | 易支付网站的防火墙拦截了你的服务器，把服务器 IP 加入白名单 |
| `epay did not answer the query with an order` | 返回的不是订单，多半是防火墙的验证页面，处理同上；也可能这家易支付没有 `api.php` 查单接口 |
| `tls: failed to verify certificate …` | 易支付网站的 https 证书过期、域名不对或是自签的。查单必须确认对方是谁，所以这里不受 `TLS_INSECURE_SKIP_VERIFY` 影响，请换成有效的证书 |
| `epay refused the query: … 商户密钥错误` | Epay 商户 ID 或密钥填错了 |
| `the order is over …, Epay reports …` | 易支付记录的金额比订单少，没有自动到账，请人工核对 |
| `order … is paid but could not be credited` | 已付款，但入账失败，错误后面有原因，例如订阅套餐已达购买上限 |

**安全：** 商户密钥只发给你填的 Epay 端点，不跟随跳转，也不写进日志和错误信息。

**只查升级后新下的订单：** 升级前就下好的订单一律不查，也不会自动补到账，因为其中有些可能已经用「补单」、兑换码或加额度处理过。开关关着的时候下的订单也一样，以后再打开也不会查。这些订单的通知、易支付后台和本站的「补单」照常可用。

**以后用户说没到账，不要发兑换码或加额度：** 订单还是「待确认」状态，之后查到已付款会再到账一次。先看本站的计费历史：已经是「成功」的说明到账了；还是「待确认」的，在易支付后台点「补单」，或者在本站计费历史里点「补单」。这两种都会把订单结掉，不会重复到账。

**升级：** `top_ups` 和 `subscription_orders` 各加一列 `epay_checked_at` 和一个 `create_time` 索引，启动时自动完成，几十万行的表一般几秒。

**回滚：** 旧版本不认识新的列，可以直接回滚，只是不再自动查单。回滚前下单、回滚后才付款的用户，付完款会看到一个「Invalid URL」页面，因为旧版本没有跳转地址；钱照样靠通知到账。几台服务器先后升级的那几分钟里也可能这样。
