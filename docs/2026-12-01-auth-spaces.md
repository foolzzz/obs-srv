# obs-srv 鉴权设计：user、api-key、space

状态：设计稿，待确认后开发。

## 1. 背景

现在的鉴权是一张 `callers` 表：一个名字对应一个 token。所有 token 权限相同，都能读写整个 vault，名字只用来做 git 提交的作者。

要解决的问题：

- 不同的 agent 应该能看到不同范围的知识。例如某个项目的知识只给相关的 agent。
- 多个 agent 要能共用一部分知识，同时各自有自己的知识和记忆。
- key 的签发、绑定、吊销不应该要重启服务。

## 2. 目标与非目标

目标：

1. 引入 user、api-key、space 三个概念，由 api-key 决定能访问哪些 space。
2. 写入时由 agent 明确选择 space，服务提供每个 space 的规则说明供它判断。
3. 配置热生效，可以用命令行管理。
4. 现有部署和现有客户端不改配置也能继续用。

非目标（这一期不做）：

- space 之间的链接解析。
- 只读的 key，以及 space 内按分区授权。
- 管理接口对外网开放。
- OAuth、SSO。

## 3. 概念

| 概念 | 定义 |
|---|---|
| space | 一个独立的 vault：自己的目录、git 仓库、索引、分区规则。带一段说明，写明这里放什么。必须事先创建 |
| user | 人或系统。名字记为 git 提交的作者 |
| api-key | 属于一个 user，绑定若干 space。绑定了的 space 可读可写，没绑定的 space 完全不可见 |
| admin key | 只能调用管理接口，不能通过 `/v1` 或 MCP 读写 space；但管理接口的备份和归档能取走任何 space 的全部内容，每次都进审计 |

命名规则：

- space：`^[a-z0-9][a-z0-9-]{0,31}$`
- user、key：`^[A-Za-z0-9._-]{1,64}$`。key 的名字在同一个 user 内唯一。

space 之间互相隔离：链接、反链、断链、标签、搜索索引、git 历史都只在 space 内部。每个 space 内部的结果和 Obsidian 对同一个目录的结果一致。

## 4. 配置

```yaml
spaces:
  - name: default
    description: 不属于其他 space 的通用知识和记忆
  - name: recipes
    description: 和菜谱有关的笔记
    # dir: /vault/recipes   # 省略时是 <OBS_VAULT_DIR>/<name>
    # zones: [...]          # 省略时用顶层 zones，再省略用内置分区

users:
  - name: alice
    keys:
      - name: laptop-agent
        sha256: "<64 位十六进制>"
        spaces: [default, recipes]
        expires: 2027-06-30        # 可选
  - name: bot
    disabled: false
    keys:
      - name: main
        sha256: "<64 位十六进制>"
        spaces: [default]
```

校验规则，任何一条不满足，整份配置不生效：

- 名字格式不合法，或 space、user、同一 user 下的 key 重名。
- key 绑定了不存在的 space，或一个 space 都没绑定。
- `sha256` 不是 64 位十六进制，或同一个哈希出现两次。
- 两个 space 的目录相同或互相嵌套。
- `expires` 解析失败。
- `admins`（见 10.1）里的名字重复、`sha256` 不合法或与别的 key 重复、`expires` 缺失或超过 365 天。
- 配置文件位于某个 space 的目录之内。
- 有 `callers` 但没有名为 `default` 的 space。

兼容旧配置：

- 没有 `spaces` 时，只有一个 space，名字是 `default`，目录就是 `OBS_VAULT_DIR`。现有部署不用搬数据。
- `callers` 仍然可用。每个 caller 视为同名的 user，带一个同名的 key，只绑定名为 `default` 的 space（没有 `spaces` 段时，那就是唯一的 space）。新增 space 不会自动授权给 caller，想让它访问别的 space，要把它迁到 `users` 里。有 `callers` 但没有名为 `default` 的 space，配置无效。`callers` 和 `users` 可以同时存在，名字不能冲突。管理接口只列出 caller，不修改。

配置文件是唯一的数据来源。手工编辑和通过管理接口修改等价。

## 5. 请求处理

### 5.1 认证

1. 从 `Authorization: Bearer <key>` 取出 key，计算 SHA-256，和所有已配置的哈希做常数时间比较。
2. 未知的 key、已过期的 key、所属 user 被禁用，都返回 401，对外的错误信息相同。真实原因只写进日志和指标。
3. 认证失败按来源地址限流，沿用现有机制。

### 5.2 选择 space

请求头 `Obs-Space: <name>` 指明 space。

| 情况 | 结果 |
|---|---|
| 带了请求头，key 绑定了这个 space | 在这个 space 上执行 |
| 带了请求头，space 不存在或 key 没绑定 | 403 `forbidden`。两种情况错误信息相同，不暴露有哪些 space |
| 请求头格式不合法 | 400 `bad_request` |
| 没带请求头，key 只绑定了一个 space | 在那个 space 上执行 |
| 没带请求头，key 绑定了多个 space，接口是搜索或 grep | 在全部已绑定的 space 上执行，每条结果带 `space` 字段 |
| 没带请求头，key 绑定了多个 space，其他接口（包括写入） | 400 `space_required`，`details` 里列出这个 key 绑定的 space 和说明 |

写入没有默认 space。绑定了多个 space 的 key 每次写入都要明确选择。

跨 space 搜索的合并规则：各 space 分别搜索，按分数从高到低合并，分数相同时按 space 名字、再按路径排序，`limit` 作用于合并后的结果，`total` 是各 space 之和。

### 5.3 不需要 space 的接口

- `/healthz`：不变。
- `/readyz`：所有 space 都就绪时返回成功，否则返回 503，响应体只有通用的 `not_ready`，不带 space 名字；哪个 space、什么原因只写日志。这两个接口不需要认证，不能泄露 space 名字。
- `/metrics`：不再放在 API 端口上（那里返回 404），改为单独的监听，地址由 `OBS_METRICS_LISTEN` 指定，二进制默认 `off`（避免端口被占或起第二个实例时启动失败），compose 和 k8s 的清单显式开启（compose 是容器内 `127.0.0.1:9464`，k8s 是 `0.0.0.0:9464`，不进 Service）。指标里有 space 和 user 的名字，所以只给本机采集器用；容器内要给外部采集，由部署方显式映射该端口。
- `GET /v1/whoami`：返回当前 key 的信息。

```json
{
  "user": "alice",
  "key": "laptop-agent",
  "spaces": [
    {"name": "default", "description": "不属于其他 space 的通用知识和记忆"},
    {"name": "recipes", "description": "和菜谱有关的笔记"}
  ],
  "expires": "2027-06-30T00:00:00Z"
}
```

`whoami` 只列出这个 key 绑定的 space。

## 6. agent 怎么选 space

- agent 通过 `whoami` 拿到自己能用的 space 和每个 space 的说明。
- MCP 连接建立时，服务在给客户端的说明里直接附上这份列表，agent 不用先调一次 `whoami`。
- 写入前，agent 对照说明选 space：内容符合某个 space 的说明就写那里。都不符合时写说明里标为兜底的那个 space（例如 `default`）。拿不准就问用户，不要猜。这条规则写进 skill。
- 读取时，agent 从搜索结果里拿到 `space`，后续的读、反链、编辑原样带上。

## 7. MCP

- 每个工具增加可选参数 `space`，规则和请求头相同。两者都给时以工具参数为准。
- 新增工具 `whoami`。
- 每次工具调用都按当前 key 的最新配置判断权限，不在会话里缓存。key 被吊销后，已建立的会话在下一次调用时失效。

## 8. 客户端

- `pkg/api` 的 `Client` 增加 `Space` 字段和 `Whoami` 方法。
- obs-cli：增加全局参数 `--space`、环境变量 `OBS_SPACE`、配置文件里每个条目的 `space`。优先级是参数、环境变量、配置文件。新增 `obs-cli whoami`。
- obs-cli 把凭据统一叫 API key：环境变量 `OBS_API_KEY`、配置项 `api_key`/`api_key_file`/`api_key_cmd`、参数 `--api-key`；旧名 `OBS_TOKEN`、`token*`、`--token` 继续可用。新增 `obs-cli login`（用 `whoami` 校验后保存 key 和配置）和 `obs-cli logout`。没有配置时，终端里提示是否运行 login，非终端报错退出码 2。
- 只绑定一个 space 的 key，客户端什么都不用改。

## 9. 配置热生效

- 服务每 5 秒检查一次配置文件的内容哈希，也响应 `SIGHUP`。
- 新配置通过全部校验才替换旧配置，替换是原子的。校验失败时继续用旧配置，写错误日志，指标 `obs_config_reload_total{result="error"}` 加一。
- 热生效的范围：user 和 key 的增删改、key 绑定的 space、过期时间、space 的说明、新增 space、移除 space。
- 新增 space：创建目录（不存在时），初始化 git，建索引，就绪后开始提供服务。其他 space 不受影响。
- 移除 space：停止提供服务，停止后台扫描。磁盘上的数据不动。
- 修改已有 space 的 `dir` 或 `zones` 不热生效，要重启。服务在日志里提示。
- 新增 space 的目录不能和正在服务的任何 space 的目录相同或互相嵌套（按解析后的绝对路径、跟随符号链接比较，已有 space 以它正在服务的目录为准）。例如旧部署没有 `spaces`、`default` 正在服务 `OBS_VAULT_DIR` 时，热加载新增 `recipes`（默认目录 `<OBS_VAULT_DIR>/recipes`）会被整体拒绝，旧配置继续生效；需要先把数据迁出，再重启。
- 每个 space 必须是自己 git 仓库的顶层目录。目录在别的仓库里面时，服务在该目录里执行 `git init`，不会把写入提交到外层仓库。
- 本机 Docker 改为挂载配置文件所在的目录。只挂单个文件时，编辑器保存后容器里可能看不到新内容。

## 10. 管理接口

### 10.1 形态

管理接口是一个单独的 HTTP 监听，地址由 `OBS_ADMIN_LISTEN` 指定，二进制默认 `off`，端口约定为 6066。默认只允许绑定回环地址（127.0.0.0/8、`::1`、`localhost`），配置成其他地址时服务拒绝启动，除非显式设置 `OBS_ADMIN_ALLOW_PUBLISHED=true`：这时允许非回环地址（容器里要监听 `0.0.0.0`，Docker 才能把端口发布出去），服务在启动时打一条 WARN，说明这个端口只能发布在宿主机的回环地址上。它是独立的 `http.Server`，超时和优雅关闭与主服务一致，不检查 `Host` 和 `Origin`：保护它的是它监听的位置（回环地址，或只发布在宿主机回环上的端口）和 admin key。

管理口不对外网开放，从下面两条路进去，都是在本机直接运行 `obs-cli admin ...`：

- 本机 Docker：compose 在容器里设 `OBS_ADMIN_LISTEN=0.0.0.0:6066` 和 `OBS_ADMIN_ALLOW_PUBLISHED=true`，并只发布到宿主机回环：`127.0.0.1:${OBS_ADMIN_PORT:-6066}:6066`，绝不发布到所有网卡。
- k8s：StatefulSet 里 `OBS_ADMIN_LISTEN=127.0.0.1:6066`（不设 `OBS_ADMIN_ALLOW_PUBLISHED`），不放进 Service 和 Ingress，用 `kubectl port-forward pod/obs-srv-0 6066` 访问：port-forward 的终点是 Pod 自己的回环。

风险：`OBS_ADMIN_ALLOW_PUBLISHED=true` 配合把端口发布到所有网卡，会把管理接口暴露给网络，这时只剩 admin key（256 位随机生成的密钥）在保护它；“1 分钟内 3 次错误的 key 封禁 5 分钟”的限流不是防猜解的手段（密钥没法猜），只是不让吵闹的客户端刷满日志和历史。所以文档、compose 和启动时的警告都要求只发布到宿主机的回环地址。

接口修改的就是配置文件：读入、修改、校验、原子写回，然后立即走第 9 节的热生效流程，调用返回时改动已经生效。应用失败（例如新 space 的目录建不出来）时，把改动前的文件内容写回并重新加载，错误返回给调用方。配置文件要放在服务可写的位置：

- 本机 Docker：配置文件所在的目录以可写方式挂到 `/etc/obs-srv`（挂目录而不是单个文件，单文件挂载看不到编辑器的保存），`OBS_CONFIG=/etc/obs-srv/config.yaml`。
- k8s：Secret 只是种子。init container 在 `/vault/.obs-srv/config.yaml` 不存在时把它复制过去，服务用 `OBS_CONFIG=/vault/.obs-srv/config.yaml`。基础配置改用显式的 `spaces`（目录默认 `/vault/<name>`），配置目录因此不在任何 space 里；之后改 Secret 不会覆盖已有配置。init container 先对种子（以及已有的配置）运行 `obs-srv check-config <文件>`（完整校验，无副作用，出错返回非零），不合格就让 init container 失败并给出明确提示，而不是让服务反复崩溃重启。从旧版本升级，要先在 Secret 里写好 `spaces:`（含名为 `default` 的 space）。
- 启动时，配置文件位于任何 space 的目录之内则拒绝启动：它含有 key 的哈希，会被外部改动的提交流程提交进笔记。

配置文件由接口以 0600 写入（跟随符号链接，写的是目标文件），配置目录的 git 仓库只有属主可读。本机命令 `obs-srv admin-key` 在运行用户不是配置文件属主时拒绝执行（例如 sudo 之后会留下 root 属主的文件）。

所有写入配置的操作（接口的和本机命令的）是同一个事务，持有同一把锁（进程内互斥加文件锁）直到整件事做完：确认历史 → 读入修改校验写回 → 重新加载 → 提交历史；重新加载或提交失败时回滚，回滚是比较后交换：只有文件内容仍是这次事务写下的才写回旧内容，否则报冲突、不覆盖别人的改动。本机命令失败时以非零状态退出，不会打印“已吊销”却没有记录。

admin key 存在配置文件的 `admins` 里：`[{name, sha256, expires}]`，`expires` 必填，最长 365 天。管理接口不能读也不能改 `admins`（接口的编辑 API 只重写 `callers`、`users`、`spaces` 三段，其余原样保留）。admin key 只在管理口认证；普通 key 在管理口是 401；admin key 在主端口和未知 key 一样是 401。

### 10.2 命令

```bash
obs-cli admin space add recipes --description "和菜谱有关的笔记"
obs-cli admin space update recipes --description "..."
obs-cli admin space remove recipes        # 只停用，不删数据
obs-cli admin space list

obs-cli admin user add bot
obs-cli admin user disable bot
obs-cli admin user list

obs-cli admin key add --user alice --name laptop-agent --space default --space recipes [--expires 2027-06-30]
obs-cli admin key bind   --user alice --name laptop-agent --space recipes
obs-cli admin key unbind --user alice --name laptop-agent --space recipes
obs-cli admin key revoke --user alice --name laptop-agent
obs-cli admin key list

obs-cli admin audit [--limit 50]

obs-cli admin login [--url URL] [--api-key-stdin]   # 不回显，先用 whoami 验证再保存
obs-cli admin logout
obs-cli admin whoami
obs-cli admin backup  --space S [-o FILE]           # git bundle
obs-cli admin archive --space S [-o FILE]           # tar.gz，含不进 git 的区
obs-cli admin import  --space S [--force] DIR       # 上传一个 vault 目录，换进这个 space
```

`login` 把 admin key 存到 `~/.config/obs-cli/.admin.key`（权限 0600），把 `admin: {url, api_key_file}` 写进 obs-cli 的配置（遵循 `XDG_CONFIG_HOME`），默认地址 `http://127.0.0.1:6066`；验证失败时什么都不写。环境变量 `OBS_ADMIN_URL`、`OBS_ADMIN_KEY`、`OBS_ADMIN_KEY_FILE` 优先于配置。没配置 admin key 时：终端里提示是否运行 `login`，非终端报错并给出提示（退出码 2）。明文 http 只允许发往回环地址，其余必须 https。

第一个 admin key 在放配置文件的机器上用 `obs-srv admin-key gen --name N [--config PATH]` 创建（`--config` 默认取 `OBS_CONFIG`）：在容器里 `docker compose exec obs-srv obs-srv admin-key gen --name me`（Linux 上配置目录属于 uid 10001，只能这样），或 macOS Docker Desktop 上直接在宿主机对挂载的配置目录运行。

备份走管理接口：`GET /admin/v1/backup?space=S` 流式返回该 space 全部 ref 的 git bundle，`GET /admin/v1/archive?space=S` 返回该 space 目录的 tar.gz（含 `.git` 和不进 git 的区）。一致性：服务先持有该 space 的写锁，把快照写到临时文件，释放锁，再把文件发给客户端，所以慢客户端不会阻塞写入，发出去的内容就是快照那一刻的状态。space 不存在返回 404。每次成功的调用记日志和指标（`op` 为 backup、archive），并写审计：在配置的 git 历史里加一个空提交，主题是 `space.backup <space>` 或 `space.archive <space>`，作者是 admin key 的名字，信息里带来源地址，`obs-cli admin audit` 能列出；审计写不进去时，调用在发出任何数据之前就失败。审计在快照生成时写入，所以即使客户端随后中途断开，记录也在。快照写在每次调用各自的私有（0700）临时目录里，下载完成、任何失败路径、以及崩溃遗留（下次启动清理）都会删除；每个 space 同时最多 2 个备份或归档，超出返回 429；下载端 30 秒不读就被断开。

导入走 `POST /admin/v1/import?space=S[&force=1]`，请求体是 vault 目录的 tar.gz（含隐藏目录和 `.git`）；`obs-cli admin import` 边打包边上传。服务端的处理：space 必须已在配置里；没有 `force` 时，space 必须是空的（只有 `.git` 和新仓库自带的 `.gitignore`，并且提交历史为空或只有服务自己的那一次初始提交；笔记全删了但历史还在的 space 不算空；任何 git 错误都按非空处理），否则 409；解压到 space 目录旁边同一个卷上的临时目录，检查很严：只允许普通文件和目录，不允许绝对路径和 `..`，不允许任何链接（符号链接、硬链接），不允许重复路径，总字节数和条目数有上限（`OBS_IMPORT_MAX_BYTES` 默认 2 GiB、`OBS_IMPORT_MAX_FILES` 默认 20 万）。路径里除最顶层外不允许再有任何 `.git` 组件（`.GIT`、`git~1`、结尾的点、不可见字符等 git 可能当作 `.git` 的写法都算）：嵌套的仓库会让 git 去执行它 config 里指定的程序（例如 `core.fsmonitor`），所以服务端拒绝（400，指出路径），`obs-cli admin import` 在上传前也拒绝。路径深度最多 64 层，条目数上限把解压时创建的目录也算进去，压缩后的上传体同样有上限；同一时刻整个服务只做一次导入（第二个返回 409），上传 1 分钟没有进展就断开。最顶层的 `.git` 要是目录，保留历史和对象，丢弃它的 config、hooks、`objects/info/alternates` 等（这些能指定要执行的程序），只从原 config 带过来仓库的存储格式（`core.repositoryformatversion`、`extensions.objectformat`、`extensions.refstorage`，其他值和其他任何仓库扩展（例如 partial clone）都拒绝，400），这样 sha256、reftable 仓库仍可读；遗留的 `*.lock` 删除。服务端运行的所有 git 命令还统一关闭 `core.fsmonitor`、子模块递归和 hooks。换入之后做探测（HEAD 能解析、status 能跑），不行就换回旧目录。然后只让这个 space 停止服务（其他 space 继续服务）：停后台循环、拿写锁、把旧目录改名、把解压好的目录换进来，没有 `.git` 就 `git init` 并提交，重建索引，恢复服务。任何一步失败都把旧目录换回来，旧 space 照常服务。带 `force` 且旧目录有内容时，旧目录留在原处旁边，名为 `.<space>.replaced-<时间>`，响应里写明路径，不自动清理。没有 `spaces` 段的配置里唯一的 space 就是 vault 目录本身，不能被换掉，导入会拒绝并说明原因。导入记日志和指标（`op` 为 import），不进配置的 git 历史。

`space list` 对每个 space 还给出状态：是否就绪、笔记数、磁盘占用、最新提交及其时间。

`key add` 返回 key 明文，只返回这一次。key 的格式是 `obs_` 加 32 字节随机数的 base64url 编码。服务端只存 SHA-256；key 是高熵随机数，不需要慢哈希。

### 10.3 安全措施

| 措施 | 说明 |
|---|---|
| 凭证分离 | admin key 只能调管理接口，不能通过 `/v1` 或 MCP 访问 space 的内容，但管理接口里的备份和归档（`backup`、`archive`）会把任何 space 的全部内容交给它，所以 admin key 实际上能读所有 space；每一次这样的读取都会进审计（见下）。普通 key 调不了管理接口 |
| admin key 只能在本机生成 | `obs-srv admin-key gen --name N [--expires 90d|YYYY-MM-DD]` 在服务所在的机器或容器里运行，把 `obs_` 加 32 字节随机数的 base64url 编码生成的 key 打印一次，把哈希写进配置的 `admins`（同名则替换）；`obs-srv admin-key revoke --name N` 删除。管理接口不能创建、修改、列出 admin key。运行中的服务在下一次配置检查（5 秒内）起接受新 key |
| 强制过期 | admin key 必须带过期时间，默认 90 天，最长 365 天（配置校验也检查） |
| 只监听回环地址 | 见 10.1 |
| 审计 | 每次成功的管理操作是配置目录这个 git 仓库里的一个提交：作者是 admin key 的名字，信息是 `<操作> <对象>` 加来源地址，`obs-cli admin audit` 列出（时间、admin、操作、对象、来源）。本机命令 `obs-srv admin-key gen/revoke` 同样提交，作者是 `local`。失败的尝试（认证失败、校验失败）只进服务日志和指标。key 明文、哈希、token 不进提交信息和日志 |
| 配置有历史 | 配置目录是一个独立的 git 仓库（第一次管理写入时初始化，只按路径暂存配置文件），可以查看和回滚。仓库里已有的手工改动在下一次写入前先记一条 `snapshot`，作者是 `local` |
| 不能删数据 | 管理接口只能停用 space。删除数据要在本机手工操作 |
| 限流 | 先验证 admin key：合法的 key 任何时候都能通过，包括从被封禁的地址。只有错误的 bearer key 计入失败，1 分钟内 3 次封禁该地址 5 分钟，封禁期间也只有错误的 key 得到 429；完全没带凭证的请求是普通的 401，不计数、不返回 429 |
| 指标 | `obs_admin_requests_total{op,result}`、`obs_admin_auth_failures_total` |

`space remove` 只把 space 从配置里移除（数据不动）；还有 key 绑定它时拒绝，加 `force` 则先解绑。没有 `spaces` 段的旧配置（单个 `default`，目录就是 `OBS_VAULT_DIR`）不能用接口新增 space，要先把 space 列表写进配置文件。

剩余风险：admin key 泄露，并且攻击者能访问到回环端口时，他可以给自己签发一个绑定所有 space 的 key，也可以直接用 `backup` 或 `archive` 把所有 space 的内容下载走。上面的措施让这件事需要同时满足两个条件，并且一定留下审计记录，但不能完全排除。

## 11. 存储与运维

- 每个 space 一套：目录、git 仓库、索引、后台扫描、外部改动提交、git 维护。
- git 作者：名字是 user，邮箱是 `<key 名>@obs-srv.local`。历史接口的返回值增加 `key` 字段。外部改动的作者不变。
- Makefile 的 `vault-*` 目标增加 `SPACE=`。有值时操作 `/vault/<SPACE>`，没值时操作卷的根目录（单 space 的旧部署）。k8s 的对应目标相同。
- 备份按 space 做。配置目录单独备份。

## 12. 可观测

指标（在单独的监听上，见 5.3，不在 API 端口上）：

- 请求计数和延迟增加 `space` 标签。取值由配置限定，跨 space 搜索记为 `*`。
- `obs_auth_failures_total{reason}`：`unknown`、`expired`、`disabled`。
- `obs_config_reload_total{result}`：`ok`、`error`。
- `obs_admin_requests_total{op,result}`、`obs_admin_auth_failures_total`。
- 索引类指标增加 `space` 标签。

日志：访问日志增加 `user`、`key`、`space`。从不记录 key 明文。

告警：

| 条件 | 级别 |
|---|---|
| 管理接口出现认证失败 | P2 |
| 配置热加载失败 | P2 |
| 5 分钟内认证失败超过 20 次 | P3 |
| 任何 space 未就绪超过 2 分钟 | P1 |

## 13. 测试

- 配置：每条校验规则；`callers` 兼容；没有 `spaces` 时的兼容。
- 认证：未知、过期、禁用都返回 401 且错误信息相同。
- 选择 space：第 5.2 节表格里的每一行。不存在和未绑定的 space 返回相同的 403。
- 隔离（两个 space 的端到端测试）：在一个 space 写入的笔记，用只绑定另一个 space 的 key 做搜索、读取、反链、标签、历史都看不到；两个 space 里相同的路径互不影响。
- 跨 space 搜索：结果带 `space`，合并顺序和 `limit` 正确。
- 热生效：新增 key 后可用；吊销后 401；新增 space 后可读写；移除后 403 且数据还在；写入非法配置后旧配置继续生效。
- 管理接口：普通 key 被拒；admin key 调不了 `/v1/*`；绑定非回环地址时启动失败；每个命令的结果；审计记录；key 明文不出现在日志、审计和配置里。
- MCP：`space` 参数、`whoami`、吊销后下一次调用失败。

## 14. 实施顺序

1. 接口契约：`pkg/api` 的类型、请求头、错误码。
2. 服务端：配置和校验、认证、多 space、选择 space、`whoami`、跨 space 搜索、MCP。
3. 热生效。
4. 管理接口和 `obs-cli admin`。
5. obs-cli 的 `--space`、skill、Makefile、部署文档。

第 2 步完成后，单 space 的部署就可以切换使用；第 3 到 5 步是增量。
