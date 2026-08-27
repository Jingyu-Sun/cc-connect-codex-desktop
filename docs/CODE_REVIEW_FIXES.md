# Codex Desktop + Feishu 修复与优化任务

本文档把 2026-08-27 全面代码审查中的结论转成可执行任务。完成标准不仅是代码合入，还包括对应回归测试、静态检查和用户关键流程验证。

## P1：正确性与安全

- [x] **F01 飞书卡片回调统一鉴权**
  - 在执行任何卡片导航、命令、权限答复或表单提交前校验 `allow_from`、`allow_chat`、`group_only`。
  - 校验卡片中的 `session_key` 与当前应用、聊天、操作者一致；共享群会话和话题会话只允许同一聊天中的已授权用户操作。
  - 验收：未授权用户、未授权群聊、伪造会话键均不会进入 core handler；正常卡片操作不受影响。

- [x] **F02 飞书卡片回调幂等**
  - 使用飞书 `event_id` 作为稳定请求 ID 和去重键，避免平台重试重复创建 Codex turn。
  - 验收：同一 `event_id` 重放两次只触发一次 core handler；不同 `event_id` 可以发送相同文本两次。

- [x] **F03 新对话改用 Codex App Server**
  - 无对话 ID 时使用官方 App Server `thread/start` 获取准确 ID，再以 `turn/start` 发送首条消息。
  - 不再通过 Codex Desktop 输入框、辅助功能或“查找最新新增对话”猜测 ID。
  - 验收：首条消息返回的 ID 被绑定；并发创建不会串到别的对话；既有对话仍可通过 Desktop IPC 继续。

- [x] **F04 避免覆盖 Desktop 草稿**
  - 删除新对话发送链路中所有输入框清空、替换和自动提交逻辑。
  - 验收：实现不再需要 macOS 辅助功能权限，也不会操作 Desktop composer。

## P2：状态、去重与资源使用

- [x] **F05 显式标记待创建的新对话**
  - Session 增加明确、可持久化的待创建状态，替代通过名称和空 ID 猜测。
  - 只有 `/chat new` 创建的待创建对话在无消息返回列表时才会被清理。
  - 验收：普通 `/new <名称>` 会话不会被 `/chat list` 误删；待创建对话仍按产品流程自动清理。

- [x] **F06 使用稳定消息身份进行临时记录去重**
  - 临时卡片消息与持久历史的合并优先使用请求/turn/item 身份，不再仅按文本去重。
  - 验收：连续发送相同文本（例如“继续”）不会丢失；同一条实时响应和落盘响应不会重复显示。

- [x] **F07 限制历史与卡片状态缓存**
  - Desktop 历史缓存、页面状态和卡片 turn 状态增加容量/TTL 清理，缩小锁粒度。
  - 验收：长期运行时缓存有明确上限；并发读取不同对话不会全部阻塞在同一把全局锁上。

- [x] **F08 降低对话日志轮询成本**
  - 仅在 turn 运行期间轮询，完成后停止；避免无任务时持续打开 rollout 文件。
  - 验收：已有对话完成后 watcher 退出；发送下一条消息时可重新启动。

- [x] **F09 完善项目索引**
  - 支持 Desktop 项目的多个根目录；当侧边栏顺序不完整时补齐未出现在顺序数组中的项目。
  - 批量计算项目对话数，避免逐项目查询。
  - 验收：多根项目可完整匹配对话；顺序数组遗漏的项目仍可见；结果顺序稳定。

## P3：维护性与文档

- [x] **F10 清理失效观察器基础设施**
  - 删除当前生产实现永远关闭的 `BoundChatObserver`、重启恢复 watcher 和相关 workspace pinning 分支。
  - 保留拉取式历史刷新，不引入每个对话的永久连接。

- [x] **F11 清理 Accessibility 与死代码**
  - 删除 `desktop_accessibility_*`、输入框 JavaScript 提交、`VisibleIDs` / `FindNew`、草稿探测等不再使用的实现和测试。
  - Desktop UI 只保留打开/重新挂载指定既有对话所需的最小 deep link 能力。

- [x] **F12 附件安全与生命周期**
  - Codex 临时附件使用仅当前用户可读写的权限，并在 session 结束后清理本次创建的文件。
  - 验收：文件权限为 `0600`，目录权限为 `0700`，关闭 session 后不残留本次临时文件。

- [x] **F13 i18n 与文档同步**
  - 新增/变更的用户可见字符串全部走 i18n；移除硬编码双语 toast。
  - README 描述当前卡片内新建/发送流程，删除 Accessibility 权限说明，安全示例不使用 `allow_from = "*"`。

- [x] **F14 拆分无关改动**
  - 移除已删除的永久观察器接口所对应的无效测试；daemon 的独立修复保留并在文档中说明其用途。
  - 保留的 daemon 修复仅有两项：macOS `launchd status` 正确区分“plist 已安装”和“任务已加载”，以及将通用 `CheckLinger` stub 排除于 Darwin，避免与 `launchd.go` 的实现冲突；它们不参与 Codex/飞书消息链路。

## 最终验证

- [x] `gofmt` / `git diff --check`
- [x] `go vet -tags no_web ./...`
- [x] `go test -p 1 -tags no_web ./...`
- [x] `go test -tags no_web ./core -run TestCUJ -count=1`
- [x] `go test -race -tags no_web ./agent/codex ./core ./platform/feishu ./daemon`
- [x] 隔离协议测试：以临时 `CODEX_HOME` 启动 Desktop 内置 App Server，`thread/start` 返回准确 ID `01a0425e-cfed-7ad2-acd4-3af07398dd1c`；未发送 turn，也未读取或修改真实用户对话，测试目录随后已删除。

本地部署使用 `NO_WEB` 构建，因此验证使用 `no_web` build tag。仓库的普通 Web 构建依赖预先生成且被忽略的 `web/dist`；不生成前端资源时直接执行 `go test ./...` 会在 embed 阶段失败，这不是 Go 代码测试失败。
