# 交接文档（2026-12-08 12:30 UTC）

本文按仓库所有者的要求写在 `docs/handoff.md`（AGENTS.md 规定只有所有者明确要求时才能在 `docs/` 下新增文件）。交接时没有任何未提交的代码改动，本次只提交这一个文件。

仓库：`ald2015-lr/new-api-custom1`（new-api 的定制 fork）。本文件所在分支：`claude/new-api-waffo-pancake-custom-bvh3x8`，从 main `93052d205` 快进后只多这一个提交。

---

## 1. 分支和提交状态

### main
| 提交 | 内容 | 镜像 |
|---|---|---|
| `93052d20503bcb295047acda052faf9c04eee766`（#37） | NovelAI 渠道开关「Anlas 不足时按 Opus 免费规格出图」（`novelai_free_fallback`，默认关） | GHCR 已构建：`ghcr.io/ald2015-lr/new-api-custom1:latest` 和 `:93052d2`（run 47983363994，amd64 + arm64 成功），网站版本号 `custom-93052d2` |
| `8cea02c06`（#33） | 11 个中转问题修复，心跳默认 10 秒 | 已构建 |
| `5eb718d81`（#32） | provider 插件 models 为 null、Sora 非字符串 prompt 审查 | 已构建 |

所有者已经把 `93052d2` 部署到站点（截图里能用新开关），部署命令：

```bash
cd /www/wwwroot/new-api/new-api-gongyi && docker compose pull && docker compose up -d && docker image prune -f
cd /www/wwwroot/new-api/new-api-dazhouzi && docker compose pull && docker compose up -d && docker image prune -f
```

### 远程分支
- 已合并、等所有者在 GitHub 上手动删除（git 代理不允许删除远程分支，不要尝试）：`feat/novelai-free-fallback`（#37）、`fix/relay-stream-output`（#33）、`fix/rc52-leftovers`（#32）、`fix/keep-login-help-text`（#31）、`feat/keep-login-on-restart`（#30）、`sync/upstream-rc52`（#29）、`chore/deps-patch-bumps`（#28）。
- `claude/fingerprint-phase1`（`6ee7c3f79`）：模型真伪审计项目第 1 阶段的备份，属于另一个会话 `session_01YX8RLhqXawZr9Ubm4XS83B`，**不要删、不要动**。
- `claude/new-api-waffo-pancake-custom-bvh3x8`：本交接分支。
- 开着的 PR 只有 dependabot 的 #36、#35、#34、#5、#4，本会话没有处理。

### 本机（云端容器）
- 共享 git 仓库 `/home/user/new-api-custom1` 检出在 `feat/novelai-native-relay`（`e3acab47d`，只在本地），**不要切换它的检出**，新工作一律用 `git worktree add` 放在 `/home/user/` 下。
- `/home/user/nac-handoff`：本交接分支的 worktree，交接后可以 `git -C /home/user/new-api-custom1 worktree remove /home/user/nac-handoff`。
- `/home/user/new-api-custom` 是空仓库（远程 `henfailsf2/new-api-custom` 不存在），与本项目无关。
- 每小时巡检定时任务 `trig_01F9EXa4mTwxiK1NAudAvBtZ` 已停用。

---

## 2. 每项任务的进度

### 2.1 NovelAI 免费规格兜底（#37）：已上线，已收尾
- 开关位置：渠道 → 编辑 NovelAI 渠道 →「请求与响应」→「请求处理」，「放大（2 倍超分）」下面。
- 行为、计费、日志的完整说明在 DEPLOY.md 第二十三节和 PR #37 正文。
- 本地按 CI 同一套检查在 `51a2c2067` 上全部通过（`ff7d22d2d` 只多改了 DEPLOY.md）；模拟 NovelAI 的端到端实测全部通过（开关关时 27 组请求和 main 一致）。
- GitHub 上的 PR 检查 run 47900257264 从 2026-12-07 19:22 起一直卡在 queued、没有任何 job，取消和强制取消都返回 409「has not been queued yet」。所有者同意按本地检查结果合并。合并后 `closed` 事件触发的 CI run 47983364272 在同一提交 `ff7d22d2d` 上**通过**。卡住的 47900257264 仍挂着，不影响任何东西。

### 2.2 所有者最新的两个要求（2026-12-08）：**只做了分析，还没改代码**
所有者在操练场用 `nai-diffusion-5-full` 发「test」，得到 `请求发生错误: Not enough Anlas. Required: 30, Available: 1`（响应 1.69 秒），并提出：

**(a)「使用日志会写『已按 NovelAI 免费规格生成』，这个去掉不要显示」**
- 这条说明来自 `relay/channel/novelai/free.go:1004`（`freeOutcome.notes()` 的第一条，key 是 `Generated within NovelAI's free limits`）。
- 要一起改的地方：7 个语言包第 3281 行附近和 `web/src/i18n/static-keys.ts:124`（删 key 前跑 `node scripts/sync-i18n.mjs` 确认没有其他引用）；测试 `relay/channel/novelai/adaptor_test.go:5783-5785`（`freeNotes` 辅助函数）、`router/relay_router_test.go:2215`、`2245`；DEPLOY.md 第二十三节「计费与日志」段落和开关说明文字里提到这条说明的地方。
- **还没问清的**：只去掉这一条，还是连「尺寸 A → B」「步数 40 → 28」「N 张逐张生成」「N 张中生成了 k 张」「已关闭 Enhance Max」也一起去掉。我的倾向：先确认，默认只去掉「已按 NovelAI 免费规格生成」这一条（其他几条不提“免费”，只解释图为什么变小），管理员诊断 `novelai_free_fallback` 和服务器日志保持不变。

**(b)「为什么会这样？我已经开启了免费了」——分析结论（未回复所有者）**
- 转换路由（聊天、操练场）不传尺寸时默认画布是 1024×1024（`generation.go:42` `defaultSide`），默认 28 步（`generation.go:51`），一张。这个请求**本来就在 Opus 免费规格内**。
- 开关的设计是：请求已在免费规格内时不重发（`free.go` 里 `!plan.reduces()` 分支），原样返回 NovelAI 的 402。所以开关没起作用是预期行为，不是 bug。
- NovelAI 要 30 Anlas：按网页端公式，1 MP、28 步一张是 ceil(19.99)=20，V5 再乘 1.5 = 30。说明这个账号现在生成 V5 **不免费**：要么不是 Opus 订阅，要么 Opus 的 V5 免费额度已用完（调研结论：V5 只在用量条没用完时免费；V3、V4、V4.5 在 Opus 下不限次免费）。账号剩 1 Anlas，任何 V5 图都付不起。
- 能让这类请求成功的只有换模型：用 `nai-diffusion-4-5-full` / `nai-diffusion-4-5-curated`。#37 的设计里明确「不把 V5 换成 V4.5」，所以现在不会自动换。
- 还没确认是哪种情况（非 Opus 还是 V5 额度用完）：`relay/channel/novelai/account.go` 读 `/user/subscription` 时拿到了订阅等级但没有保存，可以请所有者在 NovelAI 网页账户页确认。

---

## 3. 还没跑的检查（及命令）

1. **真实 NovelAI 账号上的验证**（这台机器连不上 novelai.net，只用假 NovelAI 测过）。所有者在 Anlas 用完的 **Opus** 账号渠道上、开关打开后，发一张 1536×1536、模型用 V4.5（V5 额度用完时 V5 不会成功，见 2.2）：
   - 预期成功，图是 1024×1024，使用日志有「尺寸 1536x1536 → 1024x1024」。
   - 服务器日志：`docker compose logs new-api | grep -E '免费规格|free limits|free fallback'`，应有「改按 Opus 免费规格重发」一行和 `格式转换诊断: code="novelai_free_fallback"` 一行（控制台日志详情不显示转换诊断）。
2. **#37 未在 MySQL / PostgreSQL 上跑**（没有数据库变化，只用了 SQLite）。
3. **只有 Go 测试覆盖、没有端到端实测的路径**：原生 multipart 表单、2 倍放大、「隐藏上游余额不足报错」、免费调用的 429 重试和断线、原生 msgpack 流。
4. **改 2.2(a) 之后要跑的检查**（Go 命令都要 `GOWORK=off`）：
   ```bash
   gofmt -l $(git diff --name-only origin/main...HEAD -- '*.go')
   GOWORK=off go vet ./... && GOWORK=off go build ./...          # 根模块需要 web/dist 占位：mkdir -p web/dist && touch web/dist/index.html
   (cd relaykit && GOWORK=off go vet ./... && GOWORK=off go build ./...)   # tokenkit、pluginkit 同样
   GOWORK=off go test -count=1 ./relay/channel/novelai/ ./router/ ./i18n/
   GOFLAGS=-count=1 make test
   cd web && bun install --frozen-lockfile && bun run typecheck \
     && ./node_modules/.bin/oxlint -c .oxlintrc.json <改动的 ts/tsx> \
     && ./node_modules/.bin/oxfmt -c .oxfmtrc.json --check <改动的前端文件> \
     && node scripts/sync-i18n.mjs && bun run test && bun run build
   ```
   `-race` 时 `controller` 包在 main 上也要约 640 秒，超过默认 10 分钟，要加 `-timeout 30m`；`relay/channel/novelai` 单独跑约 440 秒，机器忙时也会超时。GitHub 上的 CI 不跑 `-race`。

---

## 4. 已知风险和坑

- **NovelAI 计价没有官方文档可核对**（docs.novelai.net 连不上），以下几点仍未确认：免费尺寸的图生图/局部重绘是否真不扣 Anlas；402 是否完全不扣 Anlas；Opus 账号 402 的确切文字；每张 V5 图占多少免费额度；带缓存的 Precise Reference 加价。
- **V5 额度用完时开关帮不上忙**（见 2.2(b)），所有者目前就处在这种情况，容易以为开关坏了。
- **非 Opus 账号**（Tablet、Scroll）打开开关后，重发的小图照常花 Anlas。
- **「Anlas 不足」记录只在内存**：每个 KEY 10 分钟，重启清空，多节点各记各的；多 KEY 渠道没有余额查询，只能靠到期或付费请求成功来解除。
- **GitHub 访问限制**：只能用 `gh api`（REST），GraphQL 和 `gh pr`/`gh issue` 不可用；`actions/permissions`、用户级接口被代理拒绝；githubstatus.com 连不上；git 代理不能删远程分支。PR 检查卡住时无法取消，也不能为重跑 CI 推空提交或关了 PR 再重开（重开也不在 `ci.yml` 的触发类型里）。
- **开 PR 时**：正文按 `.github/PULL_REQUEST_TEMPLATE.md` 的版式写（去掉开头的 HTML 注释，模板只当版式），服务端会把正文末尾的署名改成自己的格式，属于预期；合并用 squash，`sha` 填完整 SHA；改了上游已有文件要在 DEPLOY.md 第三节登记。
- **提交约定**：中文标题和正文；不写任何真实密码、密钥、数据库地址；提交、PR 和代码里不写会话所用模型的标识（只有提交尾注的 Co-Authored-By 行例外）；不改 git config；不 `rm -rf` 变量路径。
- **副管理员不能看到任何充值信息**（已有功能，改动时不要破坏）。
- **和审计项目的冲突**：另一个会话合并 main 时，会在 DEPLOY.md（#37 占了第二十三节，第三节两边都加行）、7 个语言包和 `static-keys.ts` 上产生文本冲突，两边都保留即可。
- **云端机器会重启**：2026-12-08 01:23 前后重启过一次，磁盘文件都在，但后台进程会丢。scratchpad 里的调研材料（NovelAI 计价、设计文档、e2e 工具）没有进仓库，换机器后就没了。
- **磁盘**：可用约 7 GB，Go 编译缓存约 6 GB；低于 4 GB 时运行 `find /root/.cache/go-build -type f -mmin +60 -delete`。

### 不归本会话管的
- **模型真伪审计（FINGERPRINT_SPEC）**：在会话 `session_01YX8RLhqXawZr9Ubm4XS83B` 做，第 1 阶段已完成并推到 `claude/fingerprint-phase1`。我给所有者的建议（所有者是否采纳未知）：第 1 阶段先不合进 main（带新数据表、多数功能未接线），第 2 阶段验收后一次性开 PR；NovelAI 已在 main，可以先合 main 再开始第 2 阶段；降智和长文截断检查倾向于加，但先报成本；官方 Key 在第 2 阶段准确率评测前决定。
- **非流式 Claude Messages / OpenAI Responses 用量记成 0/0**：所有者决定等 new-api 官方修，**不要做**。

---

## 5. 原本打算的下一步

1. 用中文回复所有者 2.2(b) 的原因，并请所有者确认两件事：
   - 使用日志里只去掉「已按 NovelAI 免费规格生成」，还是免费重发的说明全部去掉；
   - 要不要加「V5 付不起时改用 V4.5 出图」。如果要，需要先设计：模型改名后按 V4.5 重建请求（V5 专用参数、Variety+ 系数按新模型换算）、Vibe 编码按模型区分（V5 的 Vibe 给 V4.5 用不了，带 Vibe 的请求可能只能放弃）、Precise Reference 是否支持、按哪个模型的价格向用户计费、使用日志是否显示换了模型。
2. 按确认的结果改代码（开新 worktree 和分支，测试先失败后通过），跑第 3 节的检查，开 PR、等 CI、squash 合并、等 GHCR 镜像，再给所有者部署命令。
3. 提醒所有者删除第 1 节列出的已合并远程分支。
