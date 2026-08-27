# Codex Desktop + 飞书/Lark 使用指南

本文介绍如何在飞书手机客户端中浏览 Codex Desktop 的项目与对话、继续已有对话、创建新对话，并通过一张可原位更新的飞书卡片查看记录和发送消息。

本功能目前仅支持 macOS。通用架构、IPC 发送方式和兼容性说明见 [Codex Desktop Integration](codex-desktop.md)；cc-connect 原有的飞书接入能力见 [飞书接入指南](feishu.md)。

## 飞书中支持的 Codex Desktop 命令

| 命令 | 作用 |
| --- | --- |
| `/project list [页码]` | 列出 Codex Desktop 项目，每页 10 个 |
| `/project select <序号\|名称\|项目ID>` | 选择项目 |
| `/project current` | 查看当前选择的项目 |
| `/chat list [页码]` | 列出当前项目的全部对话，每页 10 条，最新优先 |
| `/chat bind <序号\|对话ID\|标题>` | 绑定已有对话 |
| `/chat new [标题]` | 准备创建新对话；发送第一条消息时正式创建并绑定 |
| `/chat current` | 显示当前对话已缓存的记录页，不重新读取日志 |
| `/chat history [页码\|latest]` | 浏览已缓存的记录；不指定页码时显示最新页 |
| `/chat refresh` | 读取新增记录、更新总页数并停留在当前页 |
| `/chat latest` | 读取新增记录并跳到最新页 |

cc-connect 的其他命令继续可用。完整清单见 [Usage Guide](usage.md)。`/list`、`/switch`、`/new` 和 `/history` 管理的是 cc-connect 原生 Agent 会话；浏览 Codex Desktop 时请使用 `/project` 和 `/chat`。

## 卡片操作流程

启用飞书卡片后，项目、对话和消息操作可以在同一张卡片中完成：

1. 发送 `/project list`，打开项目列表。
2. 点击项目右侧编号。卡片原位刷新并高亮所选项目，不额外发送确认卡片。
3. 点击“对话列表”，在原卡片中进入该项目的对话列表。
4. 点击对话编号完成绑定。卡片原位刷新并高亮该对话，“查看”按钮变为可用。
5. 点击“查看”，在原卡片中打开对话详情和最新记录页。
6. 在两行高的消息框中输入内容并点击“发送”。卡片立即显示你的消息；Codex 出现第一条可见响应后，卡片自动更新一次。
7. 后续进展由用户点击“刷新”查看。“刷新”保留当前页，“最新页”重新读取后跳到最后一页。
8. 点击“← 返回对话列表”回到列表；导航按钮会明确标注返回目标。

项目列表和对话列表每页 10 条，对话详情每页 6 条可见消息。页码位于“上一页”和“下一页”之间。历史记录用不同角色标签和容器区分“你”与“Codex”；任务进行中可以显示 Codex 的阶段性说明，任务完成后刷新时会隐藏这些 commentary，只保留最终答复。

### 在卡片中创建新对话

点击对话列表底部的“新建对话”后，卡片会立即进入待创建对话的详情页：

- 此时尚未生成对话 ID，也不会在对话列表中加入临时条目。
- 在详情页发送第一条消息后，Codex App Server 创建对话并返回准确 ID，cc-connect 随即完成绑定。
- 如果没有发送消息就返回对话列表，待创建状态会被清理，不产生空对话。

需要预先指定标题时，也可以发送 `/chat new <标题>`，然后在详情卡片或飞书输入框中发送第一条消息。

## 安装要求

准备以下环境：

- macOS；
- 已安装、登录并能正常使用的 Codex Desktop；
- Go 1.25 或更高版本；
- 一个已启用机器人能力的飞书企业自建应用；
- 本仓库源码。

运行时应保持 Codex Desktop 开启，并让 Codex Desktop 与 cc-connect 使用同一个 macOS 用户账号。本实现不操作 Desktop 输入框，不需要授予 macOS“辅助功能”或“自动化”权限。

## 配置飞书应用

在[飞书开放平台](https://open.feishu.cn/)完成以下设置：

1. 创建企业自建应用并启用“机器人”能力。
2. 申请至少以下权限：
   - `contact:user.base:readonly`
   - `im:message.group_at_msg:readonly`
   - `im:message.p2p_msg:readonly`
   - `im:message:send_as_bot`
3. 在“事件与回调”中选择“使用长连接接收事件”。
4. 订阅事件 `im.message.receive_v1`。
5. 在“回调配置”中同样选择长连接，并订阅 `card.action.trigger`。
6. 创建并发布应用版本，确认自己的飞书账号位于应用可用范围内。

记下“凭据与基础信息”中的 App ID 和 App Secret。不要把真实凭据提交到 Git。

## 构建和安装

下面的构建仅包含 Codex Agent、飞书平台和无 Web UI 版本：

```bash
make build-noweb \
  AGENTS=codex \
  PLATFORMS_INCLUDE=feishu \
  NO_WEB=1

mkdir -p ~/.local/bin
install -m 755 ./cc-connect ~/.local/bin/cc-connect-codex-desktop
~/.local/bin/cc-connect-codex-desktop --version
```

## 创建配置文件

推荐把配置保存在 `~/.cc-connect/config.toml`。先创建只允许当前用户访问的目录：

```bash
mkdir -p ~/.cc-connect
chmod 700 ~/.cc-connect
```

配置示例：

```toml
language = "zh"

[[projects]]
name = "codex"
mode = "multi-workspace"
base_dir = "/Users/你的用户名/Workspace"
reset_on_idle_mins = 0

# 只有需要 /shell、/show、/dir、/diff、/web、/restart 或 /upgrade
# 等特权命令时才配置。建议先用 /whoami 获得自己的 open_id。
# admin_from = "ou_xxxxxxxxxxxxxxxx"

[projects.agent]
type = "codex"

[projects.agent.options]
backend = "desktop"
mode = "suggest"
# codex_home = "/Users/你的用户名/.codex"

[[projects.platforms]]
type = "feishu"

[projects.platforms.options]
app_id = "cli_xxxxxxxxxxxxxxxx"
app_secret = "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
enable_feishu_card = true
thread_isolation = true
allow_from = "ou_替换成你自己的飞书_open_id"
```

保存后限制凭据文件权限：

```bash
chmod 600 ~/.cc-connect/config.toml
```

关键配置说明：

- `backend = "desktop"` 启用 Codex Desktop 项目与对话控制。
- `mode = "multi-workspace"` 是 `/project` 和 `/chat` 命令的前提。
- `base_dir` 设置 cc-connect 的多工作目录边界和默认路由；项目选择使用 Codex Desktop 的项目索引。
- `reset_on_idle_mins = 0` 避免空闲超时清除当前绑定。
- `enable_feishu_card = true` 启用原位更新卡片，因此必须订阅 `card.action.trigger`。
- `thread_isolation = true` 让群聊中的不同话题分别保存项目和对话绑定；私聊不受影响。
- `allow_from` 限制可使用机器人的飞书用户。首次可暂时不填，发送 `/whoami` 获得 open ID 后再写入并重启。
- `codex_home` 仅在 Codex Desktop 使用非默认状态目录时设置。

## 首次启动和验证

确保 Codex Desktop 已打开，然后前台启动：

```bash
~/.local/bin/cc-connect-codex-desktop \
  --config ~/.cc-connect/config.toml \
  --force
```

日志应显示多工作目录模式、飞书平台就绪、cc-connect 正在运行，以及飞书 WebSocket 已连接。然后在飞书中依次执行：

```text
/whoami
/project list
```

通过卡片选择项目和对话，点击“查看”，再从详情卡片发送一条测试消息。Codex 显示第一条响应后，点击“刷新”确认后续内容能够读取。

## 作为 macOS 后台服务运行

前台验证正常后，建议安装为用户级后台服务，这样退出终端后连接仍会保持：

```bash
~/.local/bin/cc-connect-codex-desktop daemon install \
  --config ~/.cc-connect/config.toml \
  --force \
  --no-capture-secrets

~/.local/bin/cc-connect-codex-desktop daemon status
~/.local/bin/cc-connect-codex-desktop daemon logs -f
```

常用服务操作：

```bash
~/.local/bin/cc-connect-codex-desktop daemon start
~/.local/bin/cc-connect-codex-desktop daemon stop
~/.local/bin/cc-connect-codex-desktop daemon restart
~/.local/bin/cc-connect-codex-desktop daemon uninstall
```

后台服务不意味着 Codex Desktop 可以退出：飞书长连接由 cc-connect 维持，而继续已有 Codex 对话仍依赖正在运行的 Codex Desktop。

## 消息与历史记录行为

- 从详情卡片发送时，用户消息会先作为临时记录显示；落盘后按稳定消息身份与持久历史合并，避免同一答复重复出现。
- 卡片只自动等待并显示 Codex 的第一条可见响应，随后停止自动更新，避免执行期间频繁修改卡片。
- “刷新”按需增量读取 Desktop rollout 日志并保持当前页；“最新页”读取后跳到新增消息所在的最后一页。
- 直接在飞书输入框发送普通消息也会进入已绑定的 Codex 对话，但回复使用 cc-connect 的普通消息流程，不局限于同一详情卡片。
- cc-connect 不为每个绑定对话保持永久 IPC 连接；只有正在处理由 cc-connect 发起的 turn 时才运行 watcher。

## 排错

### 飞书完全没有回复

检查应用是否已发布、账号是否在可用范围、`im.message.receive_v1` 是否使用长连接订阅，以及 App ID/App Secret 是否正确。查看后台日志确认飞书 WebSocket 已连接。

### 卡片能显示，但点击按钮报错或无响应

确认“回调配置”已选择长连接并订阅 `card.action.trigger`。修改飞书应用配置后需要创建和发布新版本。

### `/project list` 没有项目

确认项目已显示在 Codex Desktop 左侧边栏，Codex Desktop 与 cc-connect 使用同一 macOS 用户，并检查 `codex_home` 是否正确。

### `/chat list` 没有对话

先选择项目，并确认该项目在 Desktop 中有用户创建且未归档的对话。

### 无法向已有对话发送消息

确认 Codex Desktop 正在运行并已登录。可以在 Desktop 中打开目标对话一次，然后重试；后台会在找不到对话 owner 时自动尝试重新挂载一次。

### 新对话无法发送第一条消息

确认 Codex Desktop 应用安装完整并已登录。查看日志中 Codex App Server 的启动或 `thread/start` 错误。

### Desktop 中有新消息，但卡片没有变化

这是按需刷新设计。点击“刷新”保留当前页，或点击“最新页”读取并跳到最后一页；命令分别为 `/chat refresh` 和 `/chat latest`。

## 安全建议

- `config.toml` 包含 App Secret，应保持 `0600` 权限且不得提交到 Git。
- 将 `allow_from` 设置为自己的飞书 open ID；多人使用时显式列出可信用户。
- 只有确实需要本机文件和 Shell 管理命令时才配置 `admin_from`，不要在共享机器人中使用 `admin_from = "*"`。
- cc-connect、Codex Desktop 和配置文件应属于同一个受信任的 macOS 用户。
