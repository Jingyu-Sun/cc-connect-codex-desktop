# cc-connect：Codex Desktop + 飞书增强版

这个分支让飞书手机客户端可以按照 Codex Desktop 的“项目 / 对话”结构浏览并继续本机任务：

- `/project list` 读取 Codex Desktop 左侧边栏中的项目，不扫描 `base_dir` 猜测项目。
- `/chat list` 显示所选项目的全部 Desktop 对话，按最近更新时间排序并分页。
- `/chat bind` 绑定已有对话；普通飞书消息通过 Codex Desktop 本地 IPC 继续同一对话。
- `/chat new` 在所选项目中新建 Desktop 对话。
- Codex Desktop 产生的新回复会继续推送到飞书，服务重启后会恢复已绑定对话的监听。

既有对话不会被转换成 Codex Remote 对话，也不会因为手机发送消息而创建额外的远程对话。

> 当前 Desktop 控制后端仅支持 macOS。下文专门描述 `Codex Desktop + 飞书` 的安装和使用；原版 cc-connect 的通用介绍保留在文末。

## 工作原理与边界

项目和对话信息来自 `~/.codex/state_5.sqlite`。程序只把 Codex Desktop 可见的顶层用户对话映射到飞书，并排除子代理、批处理和内部执行线程。

继续已有对话时，cc-connect 会通过 `codex://threads/<id>` 让 Desktop 挂载目标对话，再把消息发送给 Desktop 的本地 IPC follower 路由。cc-connect 不启动第二个 app-server，也不争夺对话写入权。回复通过增量读取该对话的 rollout 日志返回飞书，不会回放绑定之前的旧消息。

`/chat new` 的第一条消息需要使用 Codex Desktop 的新建对话输入框；对话创建完成后，后续消息改走 IPC。深链接会让 Codex Desktop 切换到目标项目或对话，这是当前实现的预期行为。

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
  VERSION=v1.5.0-codex-feishu.12 \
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
# 等特权命令时才设置。建议使用 /whoami 获得自己的 open_id 后填写，
# 不要在多人可访问的机器人中设置为 "*"。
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
allow_from = "*"
```

然后限制凭据文件权限：

```bash
chmod 600 ~/.cc-connect/config.toml
```

说明：

- `backend = "desktop"` 启用 Desktop 项目、对话和 IPC 控制。
- `mode = "multi-workspace"` 是 `/project` 与 `/chat` 的前提。
- `base_dir` 是多工作目录模式的基础目录；`/project list` 本身读取 Desktop 数据库，不靠扫描该目录生成列表。
- `reset_on_idle_mins = 0` 防止用户长时间未发消息后自动换成新的 cc-connect 会话。
- `thread_isolation = true` 让飞书群聊中的不同话题分别保存项目和对话绑定；私聊不受影响。
- `allow_from = "*"` 允许所有能访问机器人的用户。个人部署可以先这样验证，之后建议改成 `/whoami` 返回的 open ID。
- 不使用卡片时可设置 `enable_feishu_card = false`，此时不需要 `card.action.trigger`。

### 5. 首次启动与 macOS 授权

确保 Codex Desktop 已打开，然后前台启动：

```bash
~/.local/bin/cc-connect-codex-feishu \
  --config ~/.cc-connect/config.toml \
  --force
```

首次执行 `/chat new` 时，macOS 可能要求终端或 cc-connect 控制 Codex/ChatGPT。请在“系统设置 → 隐私与安全性”中允许相关的“辅助功能”和“自动化”权限。绑定已有对话并通过 IPC 发送消息不操作输入框。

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

## 推荐使用流程

继续已有对话：

```text
/project list
/project select ai-trader
/chat list
/chat bind 1
请继续分析……
```

创建新对话：

```text
/project select ai-trader
/chat new 新研究
请开始分析……
```

项目和对话列表每页 20 条。使用 `/project list 2` 或 `/chat list 2` 查看下一页，也可以直接点击飞书卡片按钮。

## 飞书中支持的全部命令

命令支持无歧义前缀，例如 `/sw 2` 等同于 `/switch 2`。下面列出程序注册的全部内置命令；部分能力依赖 Agent、平台或可选配置。

### Codex Desktop 项目与对话

| 命令 | 作用 |
| --- | --- |
| `/project list [页码]` | 列出 Codex Desktop 左侧边栏项目，每页 20 个 |
| `/project select <序号\|名称\|项目ID>` | 选择项目并把当前飞书私聊/话题绑定到该项目 |
| `/project current` | 查看当前选择的项目 |
| `/chat list [页码]` | 列出当前项目的全部 Desktop 对话，每页 20 条，最新优先 |
| `/chat bind <序号\|对话ID\|标题>` | 绑定已有对话；兼容 `/chat bing`、`select` 和 `switch` |
| `/chat new [标题]` | 准备新对话；下一条普通消息会在 Desktop 中创建并发送 |
| `/chat current` | 查看当前绑定对话，或查看新对话是否仍在等待首条消息 |

### 通用对话与会话

这里的“会话”是 cc-connect 的兼容层概念，不等同于 Codex Desktop 左侧边栏的“对话”。使用 Desktop 后端时，优先使用 `/project` 和 `/chat`。

| 命令 | 作用 |
| --- | --- |
| `/new [名称]` | 新建 cc-connect 会话 |
| `/list` | 列出 Agent 会话 |
| `/search <关键词>` | 按名称或 ID 搜索会话 |
| `/switch <序号>` | 切换 `/list` 中的会话 |
| `/delete <序号\|列表\|范围>` | 删除会话，例如 `/delete 1,3-5,8` |
| `/name [序号] <名称>` | 命名当前或指定会话 |
| `/current` | 查看当前活跃会话 |
| `/history [n]` | 查看 cc-connect 保存的最近 n 条消息，默认 10 条；不是 Desktop 全量历史 |
| `/stop` | 停止当前执行，但保留会话供后续继续 |
| `/cancel` | 停止当前执行并重置为新会话 |
| `/compress` | 请求 Agent 压缩当前上下文，别名 `/compact` |
| `/ps <补充消息>` | 当前任务执行期间补发一条消息；空闲时不可用 |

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

Desktop IPC 对话的模型、推理强度和权限最终由 Codex Desktop 持有。对已经绑定的 Desktop 对话，建议直接在 Desktop 中设置这些选项。

### 自动化、记忆与扩展

| 命令 | 作用 |
| --- | --- |
| `/cron add <分> <时> <日> <月> <周> <任务>` | 新建周期任务 |
| `/cron addexec <分> <时> <日> <月> <周> <Shell命令>` | 新建周期 Shell 任务；需要管理员权限 |
| `/cron list` | 列出周期任务 |
| `/cron exec <id>` | 立即运行任务 |
| `/cron del <id>` | 删除任务 |
| `/cron enable <id>`、`/cron disable <id>` | 启用或禁用任务 |
| `/cron mute <id>`、`/cron unmute <id>` | 静音或恢复任务通知 |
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
| `/workspace` | 查看当前底层工作区绑定 |
| `/workspace bind <名称>` | 绑定 `base_dir` 下的工作区 |
| `/workspace route <绝对路径>` | 直接绑定本地目录 |
| `/workspace init <Git地址\|目录>` | 克隆仓库并绑定；本地目录需启用相应配置 |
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

- `/project list` 没有项目：确认 Codex Desktop 至少打开过一个项目，并检查 `~/.codex/state_5.sqlite` 是否存在。
- `/chat list` 没有对话：先执行 `/project select <项目>`；列表只包含 Desktop 可见的顶层用户对话。
- `connect to Codex Desktop IPC`：确认 Codex Desktop 正在运行，并检查 `~/.codex/ipc/ipc.sock`。
- `no-client-found`：Desktop 尚未挂载目标对话；程序会重新打开对话并安全重试一次。
- `/chat new` 报 `composer was not ready`：确认 Desktop 已登录、存在可见窗口、没有模态框遮挡，并授予辅助功能/自动化权限。
- 飞书没有任何回复：检查应用已发布、可用范围正确、事件 `im.message.receive_v1` 已使用长连接订阅，并查看 `daemon logs -f`。
- 卡片能显示但按钮无响应：订阅 `card.action.trigger`，或设置 `enable_feishu_card = false`。

## 安全说明

- `~/.cc-connect/config.toml` 包含 App Secret，应保持 `0600` 权限且不得提交。
- Desktop IPC 和 Codex 数据库只在本机访问；不要把 IPC socket 暴露到网络。
- `admin_from = "*"` 会把本机 Shell 和文件访问能力开放给所有允许用户。除单人测试外不要这样设置。
- 本功能使用 Codex Desktop 的本地私有 IPC 协议。Desktop 升级如果改变协议，cc-connect 会返回明确错误，不会自动退回 CLI 重发到另一条对话。

---

## Upstream cc-connect README

以下为上游项目的通用说明。

<p align="center">
  <img src="./docs/images/banner.svg" alt="CC-Connect Banner" width="800"/>
</p>

<p align="center">
  <a href="https://github.com/chenhg5/cc-connect/actions/workflows/ci.yml">
    <img src="https://github.com/chenhg5/cc-connect/actions/workflows/ci.yml/badge.svg" alt="CI Status"/>
  </a>
  <a href="https://github.com/chenhg5/cc-connect/releases">
    <img src="https://img.shields.io/github/v/release/chenhg5/cc-connect?include_prereleases" alt="Release"/>
  </a>
  <a href="https://www.npmjs.com/package/cc-connect">
    <img src="https://img.shields.io/npm/dm/cc-connect?logo=npm" alt="npm downloads"/>
  </a>
  <a href="https://github.com/chenhg5/cc-connect/blob/main/LICENSE">
    <img src="https://img.shields.io/badge/License-MIT-yellow.svg" alt="License"/>
  </a>
  <a href="https://goreportcard.com/report/github.com/chenhg5/cc-connect">
    <img src="https://goreportcard.com/badge/github.com/chenhg5/cc-connect" alt="Go Report Card"/>
  </a>
</p>

<p align="center">
  <a href="https://discord.gg/kHpwgaM4kq">
    <img src="https://img.shields.io/badge/Discord-Join-5865F2?logo=discord&logoColor=white" alt="Discord"/>
  </a>
  <a href="https://t.me/+odGNDhCjbjdmMmZl">
    <img src="https://img.shields.io/badge/Telegram-Group-26A5E4?logo=telegram&logoColor=white" alt="Telegram"/>
  </a>
</p>

<p align="center">
  <a href="./README.md">English</a> | <a href="./README.zh-CN.md">中文</a>
</p>

<p align="center">
  <a href="https://trendshift.io/repositories/23266" target="_blank">
    <img src="https://trendshift.io/api/badge/repositories/23266" alt="chenhg5/cc-connect | Trendshift" style="width: 250px; height: 55px;" width="250" height="55"/>
  </a>
</p>


## ❤️ Sponsor

> Want to appear here? Contact: chg80333@gmail.com | WeChat: mongorz

<details open>
<summary>Sponsors</summary>

[![Kimi](https://gcdn.moonshot.cn/growth-cdn/sponsor/kimi-en.png)](https://www.kimi.com/code/?aff=cc-connect)

Thanks to [Kimi](https://www.kimi.com/code/?aff=cc-connect) for sponsoring this project! [Kimi K3](https://www.kimi.com/blog/kimi-k3) is Moonshot AI's most capable model and the world's first open 3T-class model. With 2.8 trillion parameters, native vision, and a 1-million-token context window, K3 delivers frontier performance across long-horizon coding, knowledge work, and reasoning.

With cc-connect, you can bring Kimi CLI from your local machine into Feishu/Lark, DingTalk, Telegram, Slack, Discord, WeCom, and other instant messaging tools. Wherever you are, you can continue working on local projects through chat and ask Kimi to inspect or modify code, troubleshoot issues, run commands, and handle automation tasks.

**cc-connect already supports Kimi CLI. Try the **[Kimi Code subscription](https://www.kimi.com/code/?aff=cc-connect)**, or use the API through the Kimi Open Platform ([中文站](https://platform.kimi.com?track_id=track-78c5d46574a54286a4ff42f7331272ba&aff=cc-connect) | [Global](https://platform.kimi.ai?track_id=track-dd37b0bea7a64b99b3fe2217b398e20b&aff=cc-connect)).

---

<table>
<tr>
<td width="150"><a href="https://apinebula.com/UrO0q1"><img src="assets/sponsors/apinebula.png" alt="APINEBULA" width="120"></a></td>
<td>Thanks to APINEBULA for sponsoring this project! APINEBULA, an enterprise-grade AI aggregation platform under Galaxy Video Bureau, leverages extensive platform resources to provide developers, teams, and enterprises with stable, cost-effective access to large language model APIs. The platform integrates leading, full-powered models like Claude, GPT, and Gemini—allowing you to connect to the world's top AI models through a single API, with prices starting as low as 10% of the original cost. Designed for AI programming, Agent development, and business system integration, APINEBULA supports enterprise-grade high concurrency, formal contracts, corporate bank transfers, and invoicing services. APINEBULA provides special discounts for our software users: register using <a href="https://apinebula.com/UrO0q1">this link</a> and enter the "ccconnect" promo code during first recharge to get 10% off.</td>
</tr>

<tr>
<td width="150"><a href="https://s.qiniu.com/aUbueu"><img src="assets/sponsors/qiniu.png" alt="七牛云 Qiniu Cloud" width="120"></a></td>
<td>Thanks to <a href="https://s.qiniu.com/aUbueu">Qiniu Cloud AI</a> for sponsoring this project! Qiniu Cloud (HK:02567) is an enterprise-grade LLM MaaS platform offering one-stop access to 150+ leading global models with full protocol compatibility across all major providers. It covers text, image, audio, video, and file processing across all modalities, serving over 1.69 million enterprise and developer users worldwide. Exclusive offer for cc-connect users: enterprise customers get 12 million free tokens, and refer friends to earn up to billions of tokens in bonus.</td>
</tr>

<tr>
<td width="150"><a href="https://api.fenno.ai/register?redirect=/purchase?tab=subscription%26group=16&aff=C7KG6WBS7CQJ"><img src="assets/sponsors/fenno.png" alt="Fenno.ai" width="120"></a></td>
<td>Thanks to Fenno.ai for sponsoring this project! Fenno.ai is a stable, efficient API relay service currently providing Codex relay with full OpenAI and Anthropic protocol compatibility. It flexibly integrates with mainstream coding tools like Codex, Claude Code, and OpenCode, reliably supporting enterprise-level demands of hundreds of billions of tokens per day. Fenno.ai supports domestic and overseas entity-to-entity settlement and invoicing. Exclusive offer for cc-connect users: subscribe via <a href="https://api.fenno.ai/register?redirect=/purchase?tab=subscription%26group=16&aff=C7KG6WBS7CQJ">this link</a> for an unbeatable Coding Plan at ¥9.9 / $150 credit, and earn up to 20% bonus for each friend you refer.</td>
</tr>

<tr>
<td width="150"><a href="https://aigocode.com/invite/CYY3C85C"><img src="assets/sponsors/aigocode.png" alt="AIGoCode" width="120"></a></td>
<td>Thanks to AIGoCode for sponsoring this project! AIGoCode is an all-in-one platform that integrates Claude Code, Codex, and the latest Gemini models, providing you with stable, efficient, and highly cost-effective AI coding services. The platform offers flexible subscription plans, zero risk of account suspension, direct access with no VPN required, and lightning-fast responses. AIGoCode has prepared a special benefit for cc-connect users: if you register via <a href="https://aigocode.com/invite/CYY3C85C">this link</a>, you'll receive an extra 10% bonus credit on your first top-up!</td>
</tr>

<tr>
<td width="150"><a href="https://go.apimart.ai/gh-cc-connect"><img src="assets/sponsors/apimart.png" alt="APIMart" width="120"></a></td>
<td>Thanks to APIMart for sponsoring this project! APIMart is a low-cost API platform for AI image & video generation — GPT-Image-2 from $0.006/image, 160+ images per dollar. One async API covers both image and video: submit a task, get an ID, fetch results via polling or callback. Batch tens of thousands of images without timeouts, switch models without changing code. Pay-as-you-go with no monthly fee — <a href="https://go.apimart.ai/gh-cc-connect">sign up here</a> to get started.</td>
</tr>

<tr>
<td width="150"><a href="https://www.dmxapi.cn/register?aff=NDln"><img src="assets/sponsors/dmx-en.jpg" alt="DMXAPI" width="120"></a></td>
<td>Thanks to DMXAPI for sponsoring this project! DMXAPI provides global large model API services to 200+ enterprise users. One API key for all global models. Features include: instant invoicing, unlimited concurrency, starting from $0.15, 24/7 technical support. GPT/Claude/Gemini all at 32% off, domestic models 20-50% off, Claude Code exclusive models at 66% off! Register via <a href="https://www.dmxapi.cn/register?aff=NDln">this link</a>.</td>
</tr>

<tr>
<td width="150"><a href="https://apikey.fun/register?aff=cc_connect"><img src="assets/sponsors/apikeyfun.png" alt="APIKEY.FUN" width="120"></a></td>
<td>Thanks to APIKEY.FUN for sponsoring this project! APIKEY.FUN is a professional enterprise-grade AI relay service, dedicated to providing stable, efficient, and cost-effective AI model API access for enterprises and individual developers. The platform supports Claude, OpenAI, Gemini and other mainstream models, with prices as low as 7% of official rates. Register via <a href="https://apikey.fun/register?aff=cc_connect">this link</a> to enjoy an exclusive permanent 5% discount on all top-ups!</td>
</tr>

<tr>
<tr>
<td width="150"><a href="https://www.shengsuanyun.com/?from=CH_67XCLZGS"><img src="assets/sponsors/shengsuanyun.svg" alt="Shengsuanyun" width="120"></a></td>
<td>Thanks to Shengsuanyun for sponsoring this project! Shengsuanyun is a super factory dedicated to serving AI Native Teams, an industrial-grade AI task parallel execution platform, and a model marketplace that aggregates and supplies computing power from domestic and international LLM and image/video multimedia models such as Claude, Chatgpt, and Gemini. It guarantees no reverse engineering or data manipulation, boasts a 99.7% SLA availability across the entire site, and its <a href="https://watch.shengsuanyun.com/status/shengsuanyun">monitoring interface</a> is consistently green. Furthermore, it offers an enterprise-grade customized gateway for refined cost and access control, featuring intelligent routing, security protection, and BYOK enterprise-provided key hosting. The platform is billed on a pay-as-you-go basis and with a tokens plan (coming soon), and invoices are available. New users who register using <a href="https://www.shengsuanyun.com/?from=CH_67XCLZGS">this link</a> will receive 10 yuan in model power and a 10% bonus on their first deposit.</td>
</tr>

<tr>
<td width="150"><a href="https://visioncoder.cn"><img src="assets/sponsors/visioncoder.png" alt="VisionCoder" width="120"></a></td>
<td>Thanks to VisionCoder for supporting this project. <a href="https://visioncoder.cn">VisionCoder Developer Platform</a> is a reliable and efficient API relay service provider, offering access to mainstream AI models such as Claude Code, Codex, and Gemini. It helps developers and teams integrate AI capabilities more easily and improve productivity. Additionally, VisionCoder now offers retail channels for <strong>Claude Max 200</strong> and <strong>GPT Pro 200</strong> <strong>premium accounts</strong>, providing users with instant access to top-tier AI computing power and features.</td>
</tr>

<tr>
<td width="150"><a href="https://runapi.co/register?aff=4BXa"><img src="assets/sponsors/runapi.jpg" alt="RunAPI" width="120"></a></td>
<td>Thanks to RunAPI for sponsoring this project! RunAPI is an efficient and stable API platform—an alternative to OpenRouter. A single API Key gives you access to 150+ leading models, including OpenAI, Claude, Gemini, DeepSeek, Grok, and more, at prices as low as 10% of the original (up to 90% off), with exceptional stability. It's seamlessly compatible with tools like Claude Code, OpenClaw, and others. RunAPI offers an exclusive perk for cc-connect users: register and contact an administrator to claim ¥7 in free credit.</td>
</tr>

<tr>
<td width="150"><a href="https://camel.kr777.top/register?aff=V2z8"><img src="assets/sponsors/camel_logo.png" alt="CaMeL" width="120"></a></td>
<td>Thanks to CaMeL for sponsoring this project! In-depth cooperation with major research institutes and supercomputing centers, self-developed high-stability high-efficiency cache scheduling solution. Exclusive for cc-connect users: New registration authentication immediately receive $10 credit upon registration. Register via <a href="https://camel.kr777.top/register?aff=V2z8">this link</a>.</td>
</tr>

<tr>
<td width="150"><a href="https://unity2.ai/register?source=ccconnect"><img src="assets/sponsors/unity2ai.png" alt="Unity2.ai" width="120"></a></td>
<td>Thanks to Unity2.ai for sponsoring this project! Unity2.ai is a high-performance AI model API relay platform for individual developers, teams, and enterprises. Long-term service for top domestic enterprises, daily traffic exceeding 30 billion tokens, supporting up to 5000 RPM high concurrency. Offers balance billing, first-top-up bonus, combo subscriptions, enterprise invoicing, and dedicated integration. Register via <a href="https://unity2.ai/register?source=ccconnect">this link</a> to claim $2 credit, join the official group for an additional $10 credit — up to $12 in free credits!</td>
</tr>

<tr>
<td width="150"><a href="https://ergouapi.com/r/gh-cc-connect"><img src="assets/sponsors/ergou.png" alt="二狗 API" width="120"></a></td>
<td>Thanks to Ergou API (二狗 API) for sponsoring this project! Ergou API is an LLM API relay offering industry-low 0.1x-0.2x rates across the board, with 100% native endpoints for Claude, GPT, Gemini and other top-tier LLMs. Backed by premium IPLC routes plus dual residential ISP redundancy, Ergou API delivers stable, low-latency access nationwide. Developers and studios are welcome to <a href="https://ergouapi.com/r/gh-cc-connect">sign up</a>.</td>
</tr>

<tr>
<td width="150"><a href="https://cc.anyroute.io/register?aff=CR455DSQSKEV"><img src="assets/sponsors/anyrouteio.png" alt="AnyRoute.io" width="120"></a></td>
<td>Thanks to AnyRoute.io for sponsoring this project! AnyRoute.io is a reliable, stable, and efficient API relay platform integrating the latest Claude Code and Codex models. Transparent pricing with rates as low as 93% off official prices (just 0.7x), supports invoicing and enterprise-grade high-concurrency usage. Register via <a href="https://cc.anyroute.io/register?aff=CR455DSQSKEV">this link</a> to get started.</td>
</tr>

<tr>
<td width="150"><a href="https://aicanapi.com/register?aff=rIEy"><img src="assets/sponsors/aican.jpg" alt="aicanapi.com" width="120"></a></td>
<td>Thanks to aicanapi.com for sponsoring this project! Aican API provides high-performance, low-latency, high-concurrency API services for enterprises and developers. Claude Code models at up to 84% off, other models at 80% off official price. Doubao Seedance 2 real-person generation service with queue-free access for faster responses. Choose Aican API for simpler, more efficient, and more cost-effective enterprise-grade AI services. Register via <a href="https://aicanapi.com/register?aff=rIEy">this link</a> to get started.</td>
</tr>

<tr>
<td width="150"><a href="https://pateway.ai/?ch=2qn568&aff=DRA4VUFS"><img src="assets/sponsors/patewayai.png" alt="Pateway" width="120"></a></td>
<td>Thanks to Pateway for sponsoring this project! PatewayAI is a premium API relay service for serious AI developers, offering 100% official direct access to Claude and Codex models — no reverse engineering, no quality degradation. Transparent billing with token-level verification. Enterprise-grade concurrency, formal contracts and invoicing available. Register via <a href="https://pateway.ai/?ch=2qn568&aff=DRA4VUFS">this link</a> to get $3 free trial credit, up to 40% off on top-ups, and referral rewards up to $150!</td>
</tr>

<tr>
<td width="150"><a href="https://cy.10dianai.com/register?aff=3FQn"><img src="assets/sponsors/10dianai.png" alt="10点AI" width="120"></a></td>
<td>Thanks to 10点AI for sponsoring this project! 10dian-AI Enterprise Platform is an AI API gateway for developers and enterprises, aggregating GPT, Claude, Gemini, DeepSeek and more. Optimized for production environments with stable high-concurrency operation, avoiding interface jitter and timeout issues. Affordable pricing, stable uptime, official guarantee. Register via <a href="https://cy.10dianai.com/register?aff=3FQn">this link</a> to get ¥5 free credit!</td>
</tr>

<tr>
<td width="150"><a href="https://cloud.siliconflow.cn/i/650Yh2Z7"><img src="assets/sponsors/siliconflow.png" alt="SiliconFlow" width="120"></a></td>
<td>Thanks to SiliconFlow for supporting this project! SiliconFlow is a high-performance AI infrastructure and model API platform, providing fast and reliable access to language, speech, image, and video models in one place. With pay-as-you-go billing, broad multimodal model support, high-speed inference, and enterprise-grade stability, SiliconFlow helps developers and teams build and scale AI applications more efficiently. Register via <a href="https://cloud.siliconflow.cn/i/650Yh2Z7">this link</a> and complete real-name verification to receive ¥20 in bonus credit!</td>
</tr>


<tr>
<td width="150"><a href="https://passport.compshare.cn/register?referral_code=H65IOClRGu5CM7nn5ykfad&ytag=GPU_YY_YX_git_cc-connect"><img src="assets/sponsors/youyunzhisuan.png" alt="优云智算" width="120"></a></td>
<td>Thanks to 优云智算 for sponsoring this project! 优云智算 (UCloud AI Cloud Platform) provides stable and comprehensive domestic and international model APIs with just one key. Featuring high-value Coding Plan packages (monthly or per-use), plus stable official relay for overseas models. Supports Claude Code, Codex, and API calls. Enterprise features include high concurrency, 7x24 technical support, and self-service invoicing. Register via <a href="https://passport.compshare.cn/register?referral_code=H65IOClRGu5CM7nn5ykfad&ytag=GPU_YY_YX_git_cc-connect">this link</a> to receive ¥5 free platform credit!</td>
</tr>

<tr>
<td width="150"><a href="https://dragoncode.codes/register?ref=23ZELCPX"><img src="assets/sponsors/dragoncode.png" alt="DragonCode" width="120"></a></td>
<td>Thanks to DragonCode for supporting this project. DragonCode has prepared a special benefit for cc-connect users: register via <a href="https://dragoncode.codes/register?ref=23ZELCPX">this link</a> to get started.</td>
</tr>


<tr>
<td width="150"><a href="https://code0.ai/register?aff=5cGO"><img src="assets/sponsors/code0.svg" alt="Code0" width="120"></a></td>
<td>Thanks to Code0 for sponsoring this project! Code0 is an AI model aggregation API relay service for Chinese developers, compatible with OpenAI / Anthropic / Gemini protocols. One key for all mainstream models, stable support for Claude Code, Codex, Gemini CLI, cc-connect and more. Fixed exchange rate: ¥1.5 CNY = $1 USD API credit, transparent pricing, domestic direct connection, ready to use. Register via <a href="https://code0.ai/register?aff=5cGO">this link</a>.</td>
</tr>

<tr>
<td width="150"><a href="https://console.claudeapi.com/register?aff=GDbA"><img src="assets/sponsors/claudeapi.svg" alt="claudeapi.com" width="120"></a></td>
<td>Thanks to claudeapi.com for sponsoring this project! claudeapi is a high-quality direct Claude connection service for mid-to-high-end users. It is fully integrated with Anthropic's official first-party Keys and AWS Bedrock official channels — no reverse engineering, no intelligence degradation, no stitching. It fully preserves the official capabilities, long context, and tool-calling performance of Opus / Sonnet / Haiku. Designed specifically for Claude Code power users, Agent developers, and enterprise teams, it focuses on out-of-the-box usability and enterprise-grade stability. Invoicing and team onboarding are supported. Register via <a href="https://console.claudeapi.com/register?aff=GDbA">this link</a>.</td>
</tr>
</table>

</details>

---

<br>

<p align="center">
  <b>Control your local AI agents from any chat app. Anywhere, anytime.</b>
</p>

<p align="center">
  cc-connect bridges AI agents running on your machine to the messaging platforms you already use.<br/>
  Code review, research, automation, data analysis — anything an AI agent can do,<br/>
  now accessible from your phone, tablet, or any device with a chat app.
</p>

<p align="center">
  <img src="docs/images/connector.png" alt="CC-Connect Architecture" width="90%"/>
</p>


## 🆕 What’s New in v1.3.3

First stable of the 1.3.3 series — stabilizes beta.1 → beta.5 (≈ 235 PRs since v1.3.2) plus 7 post-beta fixes. Highlights:

- **New agents** — Devin CLI, Google Antigravity (`agy`), GitHub Copilot CLI as first-class agents (#672, #1123, #865). Hardened Cursor / OpenCode / Qoder / Kimi / Pi coverage.
- **Platform expansion** — QQ (OneBot) file send & receive (#323), QQ Bot inline keyboards (#1131), WeCom `SendFile` in WebSocket (#1199), Feishu audio + video native media (#1202), Slack Assistant API (#844), MAX webhook delivery (#818), DingTalk @mentions / richText / image / file inbound (#1188, #828, #1357), broader Weibo DM, WPS Xiezuo (金山协作).
- **Long-running turn hardening** — new `max_turn_time_mins` wall-clock cap with soft-stop + force-kill + auto-resume so a long bash / test command can no longer lock a session indefinitely (#1091).
- **New core commands** — `/timer` (one-shot delayed task), `/cancel` (interrupt current turn), `/ps` (replaces `/btw`, kept as alias), `cron add --silent`, agent-driven TTS.
- **Multi-user / permissions** — reply-to-unauthorized-IM-senders option, `@Bot/permit` ≡ `/permit` keyword matching, Bridge requires token when enabled.
- **Provider ecosystem** — NekoCode, VisionCoder, AIHubMix, MiniMax M3 presets; Claude Code 1M-context Opus + `append_system_prompt` + PermissionRequest hooks; Codex `request_user_input` app-server events; configurable `shell` + shell profile for `exec`.
- **Observability** — blackbox testing framework (P0/P1/P2 + config-switch matrix), CUJ test framework, provider-resume regression suite for codex/opencode/kimi, Pi context-usage reporter in reply footer.

⚠️ **Behavior changes (action may be required)**: Telegram/Discord `progress_style` defaults to `compact` (set `legacy` to revert); QQ Bot default `intents` now include `INTERACTION_CREATE` (custom values must include `1<<26`); DingTalk `msgtype=file` inbound now reaches the agent; engine permission keywords are @mention-tolerant; `reset_on_idle_mins` defaults to 30 min; Bridge with no token configured refuses to start. See `changelogs/v1.3.3.md` for the full themed summary.

No breaking changes. Coming from a v1.3.3-beta.*, this is a small fix-only upgrade.


## 🧩 Platform feature snapshot

High-level view of what each **built-in platform** can do in cc-connect.

**Legend**

| Symbol | Meaning |
|--------|---------|
| ✅ | Works in **stable** cc-connect with typical configuration |
| ⚠️ | Partial, needs extra config (e.g. speech / ASR), or limited by the vendor app or API |
| ❌ | Not supported or not applicable in practice |

† **QQ (NapCat / OneBot)** — unofficial self-hosted bridge; behaviour depends on your NapCat / network setup.

| Capability | Feishu | WPS Xiezuo | DingTalk | Telegram | Slack | Discord | LINE | WeCom | Weibo | **Weixin**<br>*(personal)* | QQ† | QQ Bot | Matrix |
|------------|:------:|:----------:|:--------:|:--------:|:-----:|:-------:|:----:|:-----:|:-----:|:-------------------------:|:---:|:------:|:------:|
| Text & slash commands | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Markdown / cards | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ⚠️ | ⚠️ | ❌ | ✅ | ✅ | ✅ | ⚠️ |
| Streaming / chunked replies | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Images & files | ✅ | ❌ | ✅ | ✅ | ✅ | ✅ | ⚠️ | ✅ | ❌ | ✅ | ✅ | ✅ | ✅ |
| Voice / STT / TTS | ⚠️ | ❌ | ⚠️ | ✅ | ⚠️ | ⚠️ | ❌ | ⚠️ | ❌ | ✅ | ⚠️ | ⚠️ | ❌ |
| Private (DM) | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Group / channel | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ | ⚠️ | ✅ | ❌ | ✅ | ✅ | ✅ | ✅ |

> **WeCom:** Webhook mode needs a **public URL**; long-connection / WS style setups often do not.  
> **Voice row:** many platforms need `[speech]` / TTS providers enabled in `config.toml`; values are a best-effort summary.  
> Per-platform setup: [Platform setup guides](#-platform-setup-guides) below.


## ✨ Why cc-connect?

### 🤖 Universal Agent Support
**10+ AI Agents** — Claude Code, Codex, Cursor Agent, Kimi CLI, Qoder CLI, Gemini CLI, OpenCode, iFlow CLI, Pi, Devin, Copilot — plus any agent that supports the [Agent Client Protocol (ACP)](https://agentclientprotocol.com/get-started/agents). Use whichever fits your workflow, or all of them at once.

### 📱 Platform Flexibility
**13 Chat Platforms** — Feishu, WPS Xiezuo, DingTalk, Slack, Telegram, Discord, WeChat Work, Weibo, LINE, QQ, QQ Bot (Official), Matrix, plus **Weixin (personal ilink)** for **personal WeChat**. Most platforms need **zero public IP**.

### 🔄 Multi-Agent Orchestration
**Multi-Bot Relay** — Bind multiple bots in a group chat and let them communicate with each other. Ask Claude, get insights from Gemini — all in one conversation.

### 🎮 Complete Chat Control
**Full Control from Chat** — Switch models (`/model`), tune reasoning (`/reasoning`), change permission modes (`/mode`), manage sessions, all via slash commands.

**Directory Switching in Chat** — Change where the next session starts with `/dir <path>` (and `/cd <path>` as a compatibility alias), plus quick history jump via `/dir <number>` / `/dir -`.

### 🧠 Persistent Memory
**Agent Memory** — Read and write agent instruction files (`/memory`) without touching the terminal.

### ⏰ Intelligent Scheduling
**Scheduled Tasks** — Set up cron jobs in natural language. *"Every day at 6am, summarize GitHub trending"* just works.

### 🎤 Multimodal Support
**Voice & Images** — Send voice messages or screenshots; cc-connect handles STT/TTS and multimodal forwarding.

### 📦 Multi-Project Architecture
**Multi-Project** — One process, multiple projects, each with its own agent + platform combo.

### 🌍 Multilingual Interface
**5 Languages** — Native support for English, Chinese (Simplified & Traditional), Japanese, and Spanish. Built-in i18n ensures everyone feels at home.


<p align="center">
  <img src="docs/images/screenshot/cc-connect-lark.JPG" alt="飞书" width="32%" />
  <img src="docs/images/screenshot/cc-connect-telegram.JPG" alt="Telegram" width="32%" />
  <img src="docs/images/screenshot/cc-connect-wechat.JPG" alt="微信" width="32%" />
</p>
<p align="center">
  <em>Left：Lark &nbsp;|&nbsp; Telegram &nbsp;|&nbsp; Right：Wechat</em>
</p>


## 📋 Prerequisites

> **Install in this exact order** — cc-connect is a bridge for local AI coding agents, so the agent CLI must be installed and authenticated *before* cc-connect starts. Skipping ahead will cause `cc-connect` to exit with `claudecode: claude CLI not found in PATH` (or similar for your chosen agent), and the Web UI on `:9820` will never come up.

### 1️⃣ Install your AI Agent CLI

Pick the agent you want to bridge. You need **at least one**.

```bash
# Claude Code (most common)
brew install --cask claude-code            # macOS / Linux Homebrew
# or
npm install -g @anthropic-ai/claude-code   # any platform via npm

# OpenAI Codex
npm install -g @openai/codex

# Google Gemini CLI
npm install -g @google/gemini-cli

# iFlow CLI
npm install -g @iflow-ai/iflow-cli

# Qoder CLI
curl -fsSL https://qoder.com/install | bash
```

For **Cursor Agent** and **OpenCode**, follow the official install pages:
- Cursor Agent: <https://docs.cursor.com/agent>
- OpenCode: <https://github.com/opencode-ai/opencode>

Verify the binary is on your `PATH`:

```bash
claude --version       # or: codex / gemini / opencode / qodercli / cursor-agent ...
```

### 2️⃣ Authenticate the agent

Each agent has its own login flow — run the agent once interactively so it stores credentials in your home directory:

```bash
claude login           # opens a browser to authenticate
# or
codex login            # /gemini / opencode auth — see the agent's docs
```

If you skip this step, `cc-connect` will still start, but the agent will reject every prompt with an auth error.

### 3️⃣ Install cc-connect

```bash
# npm (any platform)
npm install -g cc-connect

# Homebrew (macOS / Linux)
brew install cc-connect

# Or download a binary from https://github.com/chenhg5/cc-connect/releases
```

### 4️⃣ Start cc-connect and open the Web UI

```bash
cc-connect             # starts the service; first run auto-creates ~/.cc-connect/config.toml
```

On first launch, cc-connect prints something like:

```
Web admin:  http://localhost:9820
```

Open that URL in your browser. If `9820` is already in use, pass `--web-port 9821` or set `web_port` in `config.toml`.

> **Note:** `cc-connect web` *only* opens the browser and the config UI — it does **not** start the service. You still need `cc-connect` running in another terminal.

### 5️⃣ Configure platform bot tokens in the Web UI

In the Web UI, create a project, then add at least one platform (Feishu / Telegram / Discord / Slack / DingTalk / WeChat Work / QQ / LINE / Weixin) and paste the bot token from that platform's developer console. Save and cc-connect will hot-reload.

That's it — send a message to your bot and cc-connect will relay it to your local agent.

---

## 🚀 Quick Start

### 🤖 Install & Configure via AI Agent (Recommended)

> **The easiest way** — Send this to Claude Code or any AI coding agent, and it will handle the entire installation and configuration for you:

```bash
Follow https://raw.githubusercontent.com/chenhg5/cc-connect/refs/heads/main/INSTALL.md to install and configure cc-connect.
```


### 📦 Manual Install

**Via npm:**

```bash
npm install -g cc-connect
```

**Via Homebrew (macOS / Linux):**

```bash
brew install cc-connect
```

**Download binary from [GitHub Releases](https://github.com/chenhg5/cc-connect/releases):**

```bash
# Linux amd64 - Stable
curl -L -o cc-connect https://github.com/chenhg5/cc-connect/releases/latest/download/cc-connect-linux-amd64
chmod +x cc-connect
sudo mv cc-connect /usr/local/bin/

```

**Build from source (requires Go 1.22+):**

```bash
git clone https://github.com/chenhg5/cc-connect.git
cd cc-connect
make build
```


### ⚙️ Configure

> **💡 Tip: Use the Web UI to configure** — After installing, run `cc-connect web` to configure the web admin and open the dashboard in your browser. You can visually create projects, add platforms, manage providers, and chat with your agent — no need to manually edit TOML files. **Note:** `cc-connect web` only configures and opens the browser — you still need to run `cc-connect` separately to start the service.

If you prefer manual configuration:

```bash
mkdir -p ~/.cc-connect
cp config.example.toml ~/.cc-connect/config.toml
vim ~/.cc-connect/config.toml
```

Set `admin_from = "alice,bob"` in a project to allow those user IDs to run privileged commands such as `/dir` and `/shell`.
`admin_from` must be placed under `[[projects]]` (not under `[projects.platforms.options]`). You can use `/whoami` or `/status` to get your current `User ID`.
When a user runs `/dir reset`, cc-connect restores the configured `work_dir` and clears the persisted override stored under `data_dir/projects/<project>.state.json`.


### ▶️ Run

```bash
./cc-connect
```


### 🔄 Upgrade

```bash
# npm
npm install -g cc-connect

# Homebrew
brew upgrade cc-connect

# Binary self-update
cc-connect update           # Stable
cc-connect update --pre     # Include pre-releases
```


## 📊 Support Matrix

| Component | Type | Status |
|-----------|------|--------|
| Agent | Claude Code | ✅ Supported |
| Agent | Codex (OpenAI) | ✅ Supported |
| Agent | Cursor Agent | ✅ Supported |
| Agent | Gemini CLI (Google) | ✅ Supported |
| Agent | Qoder CLI | ✅ Supported |
| Agent | OpenCode (Crush) | ✅ Supported |
| Agent | iFlow CLI | ✅ Supported |
| Agent | Kimi CLI (Moonshot) | ✅ Supported |
| Agent | Pi (Cursor Background Agent) | ✅ Supported |
| Agent | Copilot (GitHub) | ✅ Supported |
| Agent | ACP (Agent Client Protocol) | ✅ Any [ACP-compatible agent](https://agentclientprotocol.com/get-started/agents) |
| Agent | Devin (Cognition) | ✅ Supported (via ACP) |
| Agent | Goose (Block) | 🔜 Planned |
| Agent | Aider | 🔜 Planned |
| Platform | Feishu (Lark) | ✅ WebSocket — no public IP needed |
| Platform | DingTalk | ✅ Stream — no public IP needed |
| Platform | WPS Xiezuo | ✅ WebSocket — no public IP needed |
| Platform | Telegram | ✅ Long Polling — no public IP needed |
| Platform | Slack | ✅ Socket Mode — no public IP needed |
| Platform | Discord | ✅ Gateway — no public IP needed |
| Platform | Weibo | ✅ WebSocket — no public IP needed |
| Platform | LINE | ✅ Webhook — public URL required |
| Platform | WeChat Work | ✅ WebSocket / Webhook |
| Platform | Weixin (personal, ilink) | ✅— HTTP long polling — no public IP needed |
| Platform | QQ (NapCat/OneBot) | ✅ WebSocket |
| Platform | QQ Bot (Official) | ✅ WebSocket — no public IP needed |
| Platform | Matrix | ✅ Long Polling (/sync) — no public IP needed |


## 📖 Platform Setup Guides

| Platform | Guide | Connection | Public IP? |
|----------|-------|------------|------------|
| Feishu (Lark) | [docs/feishu.md](docs/feishu.md) | WebSocket | No |
| DingTalk | [docs/dingtalk.md](docs/dingtalk.md) | Stream | No |
| WPS Xiezuo | [docs/wps-xiezuo.md](docs/wps-xiezuo.md) | WebSocket | No |
| Telegram | [docs/telegram.md](docs/telegram.md) | Long Polling | No |
| Slack | [docs/slack.md](docs/slack.md) | Socket Mode | No |
| Google Chat | [docs/googlechat.md](docs/googlechat.md) | Cloud Pub/Sub | No |
| Discord | [docs/discord.md](docs/discord.md) | Gateway | No |
| Weibo | [docs/weibo.md](docs/weibo.md) | WebSocket | No |
| WeChat Work | [docs/wecom.md](docs/wecom.md) | WebSocket / Webhook | No (WS) / Yes (Webhook) |
| Weixin (personal) | [docs/weixin.md](docs/weixin.md) | HTTP long polling (ilink) | No |
| QQ / QQ Bot | [docs/qq.md](docs/qq.md) | WebSocket | No |
| Matrix | [docs/matrix.md](docs/matrix.md) | /sync (Long Polling) | No |


## 🎯 Key Features

### 💬 Session Management

```
/new [name]       Start a new session
/list             List all sessions
/switch <id>      Switch session
/current          Show current session
/dir [path|reset] Show, switch, or reset work directory
```

Project configs rotate to a fresh session automatically after long inactivity. This prevents "context drift" where stale chat history (failed commands, debugging noise) is repeatedly re-ingested via `--continue` and starts to dominate the model's attention. The previous session is preserved and remains accessible via `/list` and `/switch`.

```toml
[[projects]]
reset_on_idle_mins = 30   # default when unset; set to 0 to disable
```

The default is **30 minutes** when unset. Set `reset_on_idle_mins = 0` to opt out and always continue the previous session.

### 🛡️ OS-User Isolation (`run_as_user`)

On Linux/macOS, a project can spawn its agent under a different Unix
user for OS-level file-system isolation from the supervisor user that
runs cc-connect. Currently supported by Claude Code.

```toml
[[projects]]
name = "claude-sandboxed"
run_as_user = "partseeker-coder"
run_as_env = ["PGSSLROOTCERT"]
```

The target user needs passwordless sudo from the supervisor, no sudo
of its own, read+write on `work_dir`, and its own `~/.claude/settings.json`
with whatever credentials the agent uses. If you authenticate via
`claude.ai` OAuth, symlink the target user's `~/.claude/.credentials.json`
to the supervisor's copy so token refresh stays in sync — see the
[environment propagation checklist](./docs/usage.md#environment-propagation-what-moves-into-the-target-users-home)
for details. See
[`docs/usage.md`](./docs/usage.md#running-agents-as-a-different-unix-user-run_as_user)
for the full setup.

Before starting cc-connect, audit the setup with:

```bash
cc-connect doctor user-isolation
```

This runs three go/no-go preflight gates and an isolation probe that
reports what the target user can and cannot read. cc-connect refuses to
start if any gate fails or if the probe detects a cross-user leak.

---

### 🔐 Permission Modes

```
/mode             Show available modes
/mode yolo        # Auto-approve all tools
/mode default     # Ask for each tool
```


### 🔄 Provider Management

```
/provider list              List providers
/provider switch <name>     Switch API provider at runtime
```


### 🤖 Model Selection

```
/model                      List available models (format: alias - model)
/model switch <alias>       Switch to model by alias
```


### 📂 Work Directory

```
/dir                         Show current work directory and history
/dir <path>                  Switch to a path (relative or absolute)
/dir <number>                Switch from history
/dir -                       Switch to previous directory
/cd <path>                   Compatibility alias for /dir <path>
```


### ⏰ Scheduled Tasks

```bash
/cron add 0 6 * * * Summarize GitHub trending
```

### 📎 Agent Attachment Send-Back

When an agent generates a local screenshot, chart, PDF, bundle, or other file, it can send that attachment back to the current chat.

First release supports:
- Feishu
- Telegram

If your agent does not natively inject the system prompt, run this once in chat after upgrading:

```text
/bind setup
```

or:

```text
/cron setup
```

This refreshes the cc-connect instructions in the project memory file so the agent knows how to send attachments back.

You can control this feature globally in `config.toml`:

```toml
attachment_send = "on"  # default: "on"; set to "off" to block image/file send-back
```

This switch is independent from the agent's `/mode`. It only controls `cc-connect send --image/--file`. Voice send-back uses the TTS config instead.

Examples:

```bash
cc-connect send --image /absolute/path/to/chart.png
cc-connect send --file /absolute/path/to/report.pdf
cc-connect send --file /absolute/path/to/report.pdf --image /absolute/path/to/chart.png
cc-connect send --tts "Hello from cc-connect"
```

Notes:
- Absolute paths are the safest option.
- `--image` and `--file` can both be repeated.
- `--tts` sends synthesized speech when the user asks for a voice reply.
- `attachment_send = "off"` disables only attachment send-back; ordinary text replies still work.
- Attachments are capped at 50 MiB by default; configure with `max_attachment_size_mb` (or `CC_MAX_ATTACHMENT_SIZE_MB` env, same MiB unit).
- This command is for generated attachments, not ordinary text replies.

📖 **Full documentation:** [docs/usage.md](docs/usage.md)


## 📚 Documentation

- [Usage Guide](docs/usage.md) — Complete feature documentation
- [INSTALL.md](INSTALL.md) — AI-agent-friendly installation guide
- [config.example.toml](config.example.toml) — Configuration template
- [CONTRIBUTING.md](CONTRIBUTING.md) — How to report issues and contribute pull requests


## 👥 Community

- [Discord](https://discord.gg/kHpwgaM4kq)
- [Telegram](https://t.me/+odGNDhCjbjdmMmZl)


## ☕ Support the Project

If cc-connect has been helpful to you, consider buying us a coffee! Your support helps us:

- 🛠️ Maintain and improve the project
- 📚 Write better documentation and tutorials
- 🐛 Fix bugs and add new features faster
- ☕ Keep the developers caffeinated

### How to Donate

**Buy Me a Coffee**: [https://buymeacoffee.com/cg33](https://buymeacoffee.com/cg33)

**WeChat Pay / Alipay**:

| WeChat Pay | Alipay |
|:----------:|:------:|
| <img src="docs/images/wechatpay.jpg" alt="WeChat Pay" width="150"> | <img src="docs/images/alipay.jpg" alt="Alipay" width="150"> |

### Thank You, Donors! 🎉

We're grateful to everyone who has supported this project. Leave your GitHub username in the donation message if you'd like to be recognized here!

<!-- Donors will be listed below -->
| Avatar | GitHub Username | Date |
|--------|-----------------|------|
| <img src="https://avatars.githubusercontent.com/u/1762560?v=4" width="40" height="40" style="border-radius: 50%;"> | [@thx0701](https://github.com/thx0701) | 2026-04-29 |


## 🤝 Commercial Cooperation

We accept the following commercial collaborations:

- **Enterprise Customization**: Custom deployment for internal AI tooling (Feishu, DingTalk, WeChat Work, Slack, etc.)
- **Technical Consulting**: AI agent integration and architecture design
- **Outsourcing Projects**: AI-related system development

**Contact**: **Email**: chg80333@gmail.com | **WeChat**: mongorz | [Telegram](https://t.me/+odGNDhCjbjdmMmZl) | [Discord](https://discord.gg/kHpwgaM4kq)


## 🙏 Contributors

<a href="https://github.com/chenhg5/cc-connect/graphs/contributors">
  <img src="https://contrib.rocks/image?repo=chenhg5/cc-connect&v=20250313" />
</a>


## ⭐ Star History

<a href="https://www.star-history.com/#chenhg5/cc-connect&Date">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=chenhg5/cc-connect&type=Date&theme=dark" />
   <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=chenhg5/cc-connect&type=Date" />
   <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=chenhg5/cc-connect&type=Date" />
 </picture>
</a>


## 📄 License

MIT License


<p align="center">
  <sub>Built with ❤️ by the cc-connect community</sub>
</p>
