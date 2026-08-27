# cc-connect：Codex Desktop + 飞书

这个分支让你可以在飞书手机客户端中浏览 Codex Desktop 项目和对话，并继续已有对话或创建新对话。

主要能力：

- 查看 Codex Desktop 左侧边栏中的项目；
- 查看项目下的全部对话，按最近更新时间分页显示；
- 绑定已有对话并从飞书继续发送消息；
- 分页查看已绑定对话的全部可见消息，并按需刷新 Codex Desktop 中的新消息；
- 直接在对话详情卡片中输入消息，并在原卡片中查看 Codex 的首次响应；
- 创建新对话；
- 将 Codex 的进度和回复发送回飞书；
- 持久保存项目和对话绑定。

当前仅支持 macOS，运行时需要保持 Codex Desktop 开启并已登录。

## 飞书中支持的全部命令

命令支持无歧义前缀，例如 `/sw 2` 等同于 `/switch 2`。部分命令依赖可选配置或 Agent 能力。

### Codex Desktop 项目与对话

| 命令 | 作用 |
| --- | --- |
| `/project list [页码]` | 列出 Codex Desktop 项目，每页 10 个 |
| `/project select <序号\|名称\|项目ID>` | 选择项目 |
| `/project current` | 查看当前选择的项目 |
| `/chat list [页码]` | 列出当前项目的全部对话，每页 10 条，最新优先 |
| `/chat bind <序号\|对话ID\|标题>` | 绑定已有对话 |
| `/chat new [标题]` | 准备创建新对话；下一条消息会通过 Codex App Server 创建并进入该对话 |
| `/chat current` | 显示已绑定对话当前页的已读取记录，不重新读取日志 |
| `/chat history [页码\|latest]` | 浏览已绑定对话中已经读取的记录；不指定页码时显示最新页 |
| `/chat refresh` | 重新读取 Codex Desktop 中的新记录，更新总页数并停留在当前页 |
| `/chat latest` | 重新读取 Codex Desktop 中的新记录并显示最新页 |

### 模型、权限与显示

| 命令 | 作用 |
| --- | --- |
| `/model`、`/model switch <序号\|名称>` | 查看或切换模型 |
| `/reasoning [序号\|级别]` | 查看或切换推理强度 |
| `/mode [名称]` | 查看或切换 Agent 权限模式 |
| `/provider [list\|add\|remove\|switch\|current\|clear]` | 管理 API Provider |
| `/allow <工具名>` | 预授权工具，在下次 Agent 会话生效 |
| `/quiet [full\|compact\|quiet]` | 切换飞书中的进度消息显示模式 |
| `/lang [en\|zh\|zh-TW\|ja\|es\|auto]` | 查看或切换机器人语言 |
| `/tts [always\|voice_only]` | 查看或切换语音合成模式；需要先配置 TTS |

Codex Desktop 对话的模型、推理强度和权限由 Desktop 管理。对于已绑定的 Desktop 对话，建议直接在 Desktop 中设置这些选项。

### 自动化、记忆与扩展

| 命令 | 作用 |
| --- | --- |
| `/cron add <分> <时> <日> <月> <周> <任务>` | 新建周期任务 |
| `/cron addexec <分> <时> <日> <月> <周> <Shell命令>` | 新建周期 Shell 任务；需要管理员权限 |
| `/cron list` | 列出周期任务 |
| `/cron exec <id>` | 立即运行周期任务 |
| `/cron del <id>` | 删除周期任务 |
| `/cron enable <id>`、`/cron disable <id>` | 启用或禁用周期任务 |
| `/cron mute <id>`、`/cron unmute <id>` | 静音或恢复周期任务通知 |
| `/cron setup` | 将 cc-connect 自动化说明写入 Agent 记忆 |
| `/timer add <延迟\|时间> <任务>` | 新建一次性定时任务，例如 `/timer add 2h 检查状态` |
| `/timer addexec <延迟\|时间> <Shell命令>` | 新建一次性 Shell 任务 |
| `/timer list` | 列出一次性定时任务 |
| `/timer del <id>` | 删除一次性定时任务 |
| `/timer mute <id>`、`/timer unmute <id>` | 静音或恢复定时任务通知 |
| `/heartbeat [status\|pause\|resume\|run]` | 查看、暂停、恢复或立即触发心跳 |
| `/heartbeat interval <分钟>` | 修改心跳间隔 |
| `/memory` | 查看项目记忆 |
| `/memory add <内容>` | 添加项目记忆 |
| `/memory global`、`/memory global add <内容>` | 查看或添加全局记忆 |
| `/commands`、`/commands list` | 列出自定义命令 |
| `/commands add <名称> <Prompt>` | 添加 Prompt 型自定义命令 |
| `/commands addexec [--work-dir <目录>] <名称> <Shell命令>` | 添加 Shell 型自定义命令；需要管理员权限 |
| `/commands del <名称>` | 删除自定义命令 |
| `/alias`、`/alias list` | 列出命令别名 |
| `/alias add <触发词> <命令>` | 添加别名，例如 `/alias add 帮助 /help` |
| `/alias del <触发词>` | 删除别名 |
| `/skills` | 列出从 `SKILL.md` 自动发现的 Skills |
| `/<skill名称> [参数]` | 调用已发现的 Skill |

### 工作目录、本机工具与中继

带“管理员”的命令要求在 `[[projects]]` 下配置 `admin_from`。这些命令能读取文件、执行程序或改变服务状态，只应开放给可信用户。

| 命令 | 作用 |
| --- | --- |
| `/workspace` | 查看当前工作区绑定 |
| `/workspace bind <名称>` | 绑定 `base_dir` 下的工作区 |
| `/workspace route <绝对路径>` | 绑定指定的本地目录 |
| `/workspace init <Git地址\|目录>` | 克隆仓库并绑定；本地目录需要启用相应配置 |
| `/workspace unbind`、`/workspace list` | 解除绑定或列出绑定 |
| `/workspace shared ...` | 管理跨项目共享工作区绑定 |
| `/dir [路径\|序号\|-\|reset]` | 查看或切换 Agent 工作目录；管理员 |
| `/show <路径[:行号或范围]>` | 查看文件、目录或代码片段；管理员 |
| `/diff [路径]` | 查看当前工作目录的 Git diff；管理员 |
| `/shell [--timeout <秒>] <命令>` | 执行 Shell 命令；管理员；快捷方式为 `!命令` |
| `/bind [项目名\|remove]` | 管理群聊中的跨项目机器人中继 |

### 状态、配置与维护

| 命令 | 作用 |
| --- | --- |
| `/status` | 查看项目、平台、用户、工作目录和会话状态 |
| `/usage` | 查看账号或模型额度，别名 `/quota` |
| `/whoami` | 查看自己的飞书 open ID，别名 `/myid` |
| `/config` | 查看可热更新的显示配置 |
| `/config get <key>` | 读取运行时配置项 |
| `/config set <key> <value>` | 修改运行时配置项 |
| `/config reload` | 重新载入配置文件 |
| `/doctor` | 执行系统诊断 |
| `/web [status\|setup]` | 查看或配置 Web UI；管理员；无 Web 构建不可用 |
| `/upgrade` | 检查并执行程序升级；管理员 |
| `/restart` | 重启 cc-connect 服务；管理员 |
| `/version` | 显示当前版本 |
| `/help` | 显示内置帮助 |

### cc-connect 原生会话命令

这些命令管理 cc-connect 自身的会话记录。使用 Desktop 后端时，浏览和选择 Codex 对话应优先使用 `/project` 和 `/chat`。

| 命令 | 作用 |
| --- | --- |
| `/new [名称]` | 新建 cc-connect 会话 |
| `/list` | 列出 Agent 会话 |
| `/search <关键词>` | 按名称或 ID 搜索会话 |
| `/switch <序号>` | 切换 `/list` 中的会话 |
| `/delete <序号\|列表\|范围>` | 删除会话，例如 `/delete 1,3-5,8` |
| `/name [序号] <名称>` | 命名当前或指定会话 |
| `/current` | 查看当前活跃会话 |
| `/history [n]` | 查看 cc-connect 保存的最近 n 条消息，默认 10 条 |
| `/stop` | 停止当前执行，但保留会话供后续继续 |
| `/cancel` | 停止当前执行并重置为新会话 |
| `/compress` | 请求 Agent 压缩当前上下文，别名 `/compact` |
| `/ps <补充消息>` | 当前任务执行期间补发消息；空闲时不可用 |

常用别名包括：`/projects`、`/chats`、`/sessions`、`/quota`、`/effort`、`/compact`、`/at`、`/remind`、`/hb`、`/cmd`、`/skill`、`/update`、`/del`、`/find`、`/sh`、`/exec`、`/run`、`/cd`、`/myid` 和 `/btw`。

## 飞书卡片 UI

配置 `enable_feishu_card = true` 并订阅 `card.action.trigger` 后，项目和对话操作都可以通过飞书卡片完成：

1. 发送 `/project list`，机器人返回项目列表卡片。
2. 点击项目右侧的编号按钮，选择该项目；列表卡片会原位刷新并高亮当前项目。点击卡片底部的“对话列表”，会在同一张卡片中进入所选项目的对话列表。
3. 也可以直接发送 `/chat list`，机器人返回当前项目的对话列表卡片。
4. 点击对话右侧的编号按钮，绑定该对话；列表卡片会原位刷新并高亮当前对话，卡片底部的“查看”按钮随即变为可用。
5. 点击“查看”，再打开该对话的最新记录页和总页数。选择项目或绑定对话时不会另外发送成功确认卡片；手动发送 `/project select` 或 `/chat bind` 时仍会收到确认。
6. 项目列表、对话列表和对话记录卡片都将当前页和总页数显示在“上一页”和“下一页”之间。对话记录卡片中的“刷新”会读取新增消息并保留当前页，“最新页”会刷新后跳到最后一页。
7. 在对话记录卡片的输入框中填写消息并点击“发送”：原卡片会立即显示你的消息；Codex 出现第一条可见响应后，原卡片再自动更新一次。后续进展点击“刷新”查看，避免执行期间不断产生新卡片。
8. 也可以直接发送普通飞书消息，消息和回复会进入已绑定的 Codex 对话；这种方式仍按普通消息发送回复。

对话卡片底部提供“查看”“新建对话”和“返回项目列表”按钮。点击“新建对话”会在原卡片中直接进入待创建对话的详情页，可以立刻在卡片输入框中发送第一条消息；Codex 返回准确对话 ID 后自动完成绑定。如果未发送消息就返回对话列表，该临时状态会被清理，不会产生无 ID 条目。项目列表的返回按钮会明确显示“返回帮助”；对话列表的返回按钮会返回当前项目所在的项目列表页。

如果需要重新显示当前记录页，可以发送 `/chat current`；跳到指定记录页使用 `/chat history <页码>`；刷新后跳到最后一页使用 `/chat latest`。如果需要为新对话预先命名，可以发送 `/chat new <标题>`。

历史记录采用按需读取：cc-connect 不需要为每个已绑定对话保持长期 IPC 连接。既有对话通过 Codex Desktop 本机 IPC 发送，新对话通过官方 Codex App Server 创建并取得准确 ID；从卡片发送时只自动显示 Codex 的首次响应，查看 Desktop 中后来产生的内容时，点击“刷新”即可从对话日志增量读取。

历史卡片使用不同的角色标签、颜色和消息容器区分“你”与“Codex”。任务执行期间的 Codex 阶段性说明会暂时显示；任务完成后刷新记录时，这些 `commentary` 内容会隐藏，只保留最终答复。

## 安装

### 1. 准备环境

需要：

- macOS；
- 已安装、登录并能正常使用的 Codex Desktop；
- Go 1.25 或更高版本；
- 一个已启用机器人能力的飞书企业自建应用；
- 本仓库源码。

如果从远程仓库重新安装：

```bash
git clone <本仓库地址> cc-connect
cd cc-connect
git checkout codex/feishu-desktop-control
```

### 2. 配置飞书应用

在[飞书开放平台](https://open.feishu.cn/)完成以下设置：

1. 创建企业自建应用并启用“机器人”能力。
2. 申请至少以下权限：
   - `contact:user.base:readonly`
   - `im:message.group_at_msg:readonly`
   - `im:message.p2p_msg:readonly`
   - `im:message:send_as_bot`
3. 在“事件与回调”中选择“使用长连接接收事件”。
4. 订阅事件 `im.message.receive_v1`。
5. 若启用交互卡片，订阅回调 `card.action.trigger`。
6. 创建版本、发布应用，并确保自己的飞书账号位于应用可用范围内。

记下“凭据与基础信息”中的 App ID 和 App Secret。不要把真实凭据提交到 Git。

### 3. 构建并安装

下面的构建只包含 Codex Agent、飞书平台和无 Web UI 版本：

```bash
make build-noweb \
  VERSION=v1.5.0-codex-feishu.19 \
  AGENTS=codex \
  PLATFORMS_INCLUDE=feishu \
  NO_WEB=1

mkdir -p ~/.local/bin
install -m 755 ./cc-connect ~/.local/bin/cc-connect-codex-feishu
~/.local/bin/cc-connect-codex-feishu --version
```

### 4. 创建配置文件

推荐把配置保存在 `~/.cc-connect/config.toml`：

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

# 只有需要 /shell、/show、/dir、/diff、/web、/restart、/upgrade
# 等特权命令时才设置。建议使用 /whoami 获得自己的 open_id 后填写。
# admin_from = "ou_xxxxxxxxxxxxxxxx"

[projects.agent]
type = "codex"

[projects.agent.options]
backend = "desktop"
mode = "suggest"

[[projects.platforms]]
type = "feishu"

[projects.platforms.options]
app_id = "cli_xxxxxxxxxxxxxxxx"
app_secret = "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
enable_feishu_card = true
thread_isolation = true
allow_from = "ou_替换成你自己的飞书_open_id"
```

然后限制凭据文件权限：

```bash
chmod 600 ~/.cc-connect/config.toml
```

关键配置：

- `backend = "desktop"` 启用 Codex Desktop 项目和对话控制。
- `mode = "multi-workspace"` 是 `/project` 与 `/chat` 的前提。
- `base_dir` 设置多工作目录模式的基础目录。
- `reset_on_idle_mins = 0` 保持当前对话绑定。
- `thread_isolation = true` 让飞书群聊中的不同话题分别保存项目和对话绑定。
- `allow_from` 设置允许使用机器人的飞书用户；发送 `/whoami` 可以获得自己的 open ID。
- 不使用卡片时可设置 `enable_feishu_card = false`，此时不需要 `card.action.trigger`。

### 5. 首次启动

确保 Codex Desktop 已打开，然后前台启动：

```bash
~/.local/bin/cc-connect-codex-feishu \
  --config ~/.cc-connect/config.toml \
  --force
```

新对话通过 Codex Desktop 自带的 App Server 创建，既有对话通过 Desktop 本机 IPC 继续；cc-connect 不操作 Desktop 输入框，也不需要 macOS“辅助功能”或“自动化”权限。

启动成功的日志应包含：

```text
multi-workspace mode enabled
platform ready ... platform=feishu
cc-connect is running
connected to wss://msg-frontier.feishu.cn/...
```

### 6. 安装为后台服务（可选）

前台验证成功后：

```bash
~/.local/bin/cc-connect-codex-feishu daemon install \
  --config ~/.cc-connect/config.toml \
  --force \
  --no-capture-secrets

~/.local/bin/cc-connect-codex-feishu daemon status
~/.local/bin/cc-connect-codex-feishu daemon logs -f
```

常用服务操作：

```bash
~/.local/bin/cc-connect-codex-feishu daemon start
~/.local/bin/cc-connect-codex-feishu daemon stop
~/.local/bin/cc-connect-codex-feishu daemon restart
~/.local/bin/cc-connect-codex-feishu daemon uninstall
```

## 首次验证

在飞书中依次发送：

```text
/whoami
/project list
```

通过项目卡片选择一个项目，然后发送：

```text
/chat list
```

通过对话卡片绑定已有对话，点击“查看”打开最新记录页，然后发送测试消息；需要查看 Desktop 中新增的内容时点击“刷新”。也可以点击“新建对话”，在随即显示的详情卡片中发送第一条消息。

## 本机 CLI 常用命令

```bash
# 查看完整 CLI 帮助
cc-connect --help

# 启动
cc-connect --config ~/.cc-connect/config.toml --force

# 飞书凭据配置
cc-connect feishu setup --project codex
cc-connect feishu bind --project codex --app '<app_id>:<app_secret>'

# 服务管理
cc-connect daemon install --config ~/.cc-connect/config.toml
cc-connect daemon status
cc-connect daemon logs -f
cc-connect daemon restart
cc-connect daemon uninstall

# 会话与定时任务
cc-connect sessions list
cc-connect sessions show <id> -n 20
cc-connect cron list

# 配置与诊断
cc-connect config path
cc-connect config format --config ~/.cc-connect/config.toml
cc-connect doctor --config ~/.cc-connect/config.toml
```

## 排错

- `/project list` 没有项目：确认项目已显示在 Codex Desktop 左侧边栏中，然后重启 Codex Desktop 和 cc-connect。
- `/chat list` 没有对话：先选择项目，并确认该项目在 Codex Desktop 中有可见对话。
- 对话记录没有更新：在记录卡片中点击“刷新”，或发送 `/chat refresh`；刷新会保留当前页，点击“最新页”或发送 `/chat latest` 可刷新并跳到新增消息。
- 无法连接 Codex Desktop：确认 Desktop 正在运行且已登录，然后重启 cc-connect。
- `/chat new` 无法发送第一条消息：确认 Codex Desktop 已安装并已登录，检查日志中是否能找到 Desktop 内置的 `codex app-server`。
- 飞书没有回复：检查应用已发布、可用范围正确，并确认 `im.message.receive_v1` 已使用长连接订阅。
- 卡片能显示但按钮无响应：订阅 `card.action.trigger`，或设置 `enable_feishu_card = false`。

## 安全说明

- `~/.cc-connect/config.toml` 包含 App Secret，应保持 `0600` 权限且不得提交。
- 建议把 `allow_from` 设置为自己的飞书 open ID。
- `admin_from = "*"` 会把本机 Shell 和文件访问能力开放给所有允许用户。除单人测试外不要这样设置。
- Codex Desktop 和 cc-connect 应运行在同一个 macOS 用户账号下。

## 上游项目

本项目基于 [chenhg5/cc-connect](https://github.com/chenhg5/cc-connect) 开发。
