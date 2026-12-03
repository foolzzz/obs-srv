# obs-srv 鉴权设计：user、api-key、vault

状态：设计稿，待确认后开发。

运行时配置已改存 SQLite catalog（原来的配置文件、热加载、配置目录的 git 历史都取消了）。本文里和这些有关的部分已按 catalog 改写；表结构、事务、种子导入、本机命令、备份恢复的细节见 [运行时配置：SQLite catalog](2026-12-01-catalog.md)。

## 1. 背景

现在的鉴权是一张 `callers` 表：一个名字对应一个 token。所有 token 权限相同，都能读写整个 vault，名字只用来做 git 提交的作者。

要解决的问题：

- 不同的 agent 应该能看到不同范围的知识。例如某个项目的知识只给相关的 agent。
- 多个 agent 要能共用一部分知识，同时各自有自己的知识和记忆。
- key 的签发、绑定、吊销不应该要重启服务。

## 2. 目标与非目标

目标：

1. 引入 user、api-key、vault 三个概念，由 api-key 决定能访问哪些 vault。
2. 写入时由 agent 明确选择 vault，服务提供每个 vault 的规则说明供它判断。
3. 改动立即生效，可以用命令行管理。
4. 现有部署的配置（包括只有 `callers` 的旧配置）作为种子导入一次，现有客户端不用改。

非目标（这一期不做）：

- vault 之间的链接解析。
- 按路径或按操作细分的授权（写范围只到 space 这一级）。
- 管理接口对外网开放。
- OAuth、SSO。

## 3. 概念

| 概念 | 定义 |
|---|---|
| vault | 一个独立的笔记库：自己的目录、git 仓库、索引、分区规则。带一段说明，写明这里放什么。必须事先创建 |
| user | 人或系统。名字记为 git 提交的作者 |
| api-key | 属于一个 user，绑定若干 vault。绑定了的 vault 可读可写，没绑定的 vault 完全不可见 |
| admin key | 只能调用管理接口，不能通过 `/v1` 或 MCP 读写 vault；但管理接口的备份和归档能取走任何 vault 的全部内容，每次都进审计 |

命名规则：

- vault：`^[a-z0-9][a-z0-9-]{0,31}$`
- user、key：`^[A-Za-z0-9._-]{1,64}$`。key 的名字在同一个 user 内唯一。

vault 之间互相隔离：链接、反链、断链、标签、搜索索引、git 历史都只在 vault 内部。每个 vault 内部的结果和 Obsidian 对同一个目录的结果一致。

## 4. 数据：catalog 和种子

运行时配置存在 catalog：数据目录里的 SQLite 文件 `obs-srv.db`。没有配置文件需要编辑。

| 对象 | 存什么 |
|---|---|
| vault | 名字、说明、目录；每个 vault 有若干 space（路径前缀、写入、git、搜索、可信规则） |
| user | 名字、是否禁用 |
| api-key | 所属 user、名字、SHA-256、过期时间、绑定的 vault |
| admin key | 名字、SHA-256、过期时间 |
| admin 账号 | 名字、bcrypt 密码哈希、是否必须改密码 |
| 审计 | 时间、操作者、操作、对象、来源、详情（JSON） |

校验规则在每次写入的事务里检查，任何一条不满足，这次操作整个失败，什么都不变：

- 名字格式不合法，或 vault、user、同一 user 下的 key 重名。
- key 绑定了不存在的 vault，或一个 vault 都没绑定。
- `sha256` 不是 64 位十六进制，或同一个哈希出现两次（API key 和 admin key 之间也不能相同）。
- 两个 vault 的目录相同或互相嵌套，或 vault 的目录是数据目录、包含数据目录。
- 过期时间解析失败。
- admin key 的过期时间缺失或超过 365 天。

种子：旧的 YAML 配置只在 catalog 是新的（为空、从没导入过种子、审计为空）时，由服务在第一次启动时导入一次（`OBS_SEED`，见 catalog 文档第 7 节），之后不再读取；格式如下，和原来的配置相同：

```yaml
vaults:
  - name: default
    description: 不属于其他 vault 的通用知识和记忆
  - name: recipes
    description: 和菜谱有关的笔记
    # dir: /data/vaults/recipes   # 省略时是 <OBS_DATA_DIR>/vaults/<name>
    # spaces: [...]                # 省略时用顶层 spaces；种子里完全没有 spaces: 键时是旧版内置的四个分区；spaces: [] 表示没有

users:
  - name: alice
    keys:
      - name: laptop-agent
        sha256: "<64 位十六进制>"
        vaults: [default, recipes]
        expires: 2027-06-30        # 可选
  - name: bot
    disabled: false
    keys:
      - name: main
        sha256: "<64 位十六进制>"
        vaults: [default]
```

- 导入走和管理操作相同的校验，在一个事务里完成；种子有任何错误（包括未知的键），服务拒绝启动，不会以空 catalog 启动。`obs-srv seed check FILE` 用同样的规则校验，不写任何东西（取代 `check-config`）。
- 没有 `vaults` 时创建一个 vault `default`，目录是 `<数据目录>/vaults/default`（不再有“数据目录本身就是唯一的 vault”）。
- 名字调整：vault 原来叫 space，vault 里的分区 space 原来叫 zone，obs-cli 的连接条目 profile 原来叫 vault。种子里还有 `zones:`、`spaces:` 下的 vault 列表（没有 `prefix` 的条目）、key 下的 `spaces:` 时被拒绝，错误信息提示改名。`OBS_DATA_DIR` 原来叫 `OBS_VAULT_DIR`，旧名字仍然有效。obs-cli 配置文件没有 `profiles:` 时，按 `vaults:` 读取，`login` 和 `logout` 写回时改成 `profiles:`。
- `callers` 仍然可以出现在种子里。每个 caller 变成同名的普通 user，带一个同名的 key，绑定 `default`。之后它们和其他 user 没有区别，管理接口可以修改。
- 种子里的进程参数（`allowed_hosts`、`allowed_origins`、`max_read_bytes`、`external_author`、`timezone`）不导入，改用环境变量（`OBS_ALLOWED_HOSTS` 等）；种子设置了而环境变量没有时，服务打警告。

catalog 是唯一的数据来源。种子导入之后，所有改动都经管理接口或本机命令。

## 5. 请求处理

### 5.1 认证

1. 从 `Authorization: Bearer <key>` 取出 key，计算 SHA-256，和所有已配置的哈希做常数时间比较。
2. 未知的 key、已过期的 key、所属 user 被禁用，都返回 401，对外的错误信息相同。真实原因只写进日志和指标。
3. 认证失败按来源地址限流，沿用现有机制。

### 5.2 选择 vault

请求头 `Obs-Vault: <name>` 指明 vault。

| 情况 | 结果 |
|---|---|
| 带了请求头，key 绑定了这个 vault | 在这个 vault 上执行 |
| 带了请求头，vault 不存在或 key 没绑定 | 403 `forbidden`。两种情况错误信息相同，不暴露有哪些 vault |
| 请求头格式不合法 | 400 `bad_request` |
| 没带请求头，key 只绑定了一个 vault | 在那个 vault 上执行 |
| 没带请求头，key 绑定了多个 vault，接口是搜索或 grep | 在全部已绑定的 vault 上执行，每条结果带 `vault` 字段 |
| 没带请求头，key 绑定了多个 vault，其他接口（包括写入） | 400 `vault_required`，`details` 里列出这个 key 绑定的 vault 和说明 |

写入没有默认 vault。绑定了多个 vault 的 key 每次写入都要明确选择。

跨 vault 搜索的合并规则：各 vault 分别搜索，按分数从高到低合并，分数相同时按 vault 名字、再按路径排序，`limit` 作用于合并后的结果，`total` 是各 vault 之和。

### 5.3 不需要 vault 的接口

- `/healthz`：不变。
- `/readyz`：所有 vault 都就绪时返回成功，否则返回 503，响应体只有通用的 `not_ready`，不带 vault 名字；哪个 vault、什么原因只写日志。这两个接口不需要认证，不能泄露 vault 名字。
- `/metrics`：不再放在 API 端口上（那里返回 404），改为单独的监听，地址由 `OBS_METRICS_LISTEN` 指定，二进制默认 `off`（避免端口被占或起第二个实例时启动失败），compose 和 k8s 的清单显式开启（compose 是容器内 `127.0.0.1:9464`，k8s 是 `0.0.0.0:9464`，不进 Service）。指标里有 vault 和 user 的名字，所以只给本机采集器用；容器内要给外部采集，由部署方显式映射该端口。
- `GET /v1/whoami`：返回当前 key 的信息。

```json
{
  "user": "alice",
  "key": "laptop-agent",
  "vaults": [
    {"name": "default", "description": "不属于其他 vault 的通用知识和记忆"},
    {"name": "recipes", "description": "和菜谱有关的笔记",
     "spaces": [{"name": "notes", "prefix": "notes/", "write": "allow", "git": true, "search_default": true}]}
  ],
  "expires": "2027-06-30T00:00:00Z"
}
```

`whoami` 只列出这个 key 绑定的 vault。每个 vault 带它的 space（前缀、说明、写入等规则；没有 space 的 vault 省略 `spaces`，整个 vault 是一个区）。MCP 连接说明里的列表同样带 space。

## 6. agent 怎么选 vault

- agent 通过 `whoami` 拿到自己能用的 vault 和每个 vault 的说明。
- MCP 连接建立时，服务在给客户端的说明里直接附上这份列表，agent 不用先调一次 `whoami`。
- 写入前，agent 对照说明选 vault：内容符合某个 vault 的说明就写那里。都不符合时写说明里标为兜底的那个 vault（例如 `default`）。拿不准就问用户，不要猜。这条规则写进 skill。
- 读取时，agent 从搜索结果里拿到 `vault`，后续的读、反链、编辑原样带上。

## 7. MCP

- 每个工具增加可选参数 `vault`，规则和请求头相同。两者都给时以工具参数为准。
- 新增工具 `whoami`。
- 每次工具调用都按当前 key 的最新 catalog 快照判断权限，不在会话里缓存。key 被吊销后，已建立的会话在下一次调用时失效。

## 8. 客户端

- `pkg/api` 的 `Client` 增加 `Vault` 字段和 `Whoami` 方法。
- obs-cli：增加全局参数 `--vault`、环境变量 `OBS_VAULT`、配置文件里每个条目的 `vault`。优先级是参数、环境变量、配置文件。新增 `obs-cli whoami`。
- obs-cli 把凭据统一叫 API key：环境变量 `OBS_API_KEY`、配置项 `api_key`/`api_key_file`/`api_key_cmd`、参数 `--api-key`；旧名 `OBS_TOKEN`、`token*`、`--token` 继续可用。新增 `obs-cli login`（用 `whoami` 校验后把 key 以 `api_key` 写进配置，不再单独写 key 文件）和 `obs-cli logout`。没有配置时，终端里提示是否运行 login，非终端报错退出码 2。
- 只绑定一个 vault 的 key，客户端什么都不用改。

## 9. 改动怎么生效

细节见 [运行时配置：SQLite catalog](2026-12-01-catalog.md) 第 8 节。

- 服务在内存里持有 catalog 的不可变快照，每个请求只读一份快照，所以一次请求看到的配置是同一个版本。
- 一次管理操作是一个 SQLite 事务，和它的审计行一起提交。会失败的步骤（建 vault 目录、`git init`、建索引）在提交前准备好，提交之后新状态才生效；失败时什么都不变，错误返回给调用方。
- 本机命令（另一个进程）的改动，服务约 1 秒内看到（轮询 `PRAGMA data_version`）。没有配置文件，没有 `SIGHUP`，没有文件哈希轮询。重读失败时保留当前状态，计入 `obs_catalog_refresh_total{result="error"}`，下一次重试。
- 立即生效的范围：user 和 key 的增删改、key 绑定的 vault、过期时间、vault 的说明、新增 vault、移除 vault、space 的增删改。space 改动只重建所在 vault 的分区和索引，其他 vault 不动。vault 的 `dir` 不能经管理接口修改（种子里写明的目录原样保留）。
- 新增 vault：创建目录（不存在时），初始化 git，建索引，就绪后开始提供服务。其他 vault 不受影响。新 vault 没有 space：整个 vault 是一个区。
- 移除 vault：从 catalog 删除这个 vault 和它的 space，停止提供服务，停止后台扫描。磁盘上的数据不动，审计详情保留被删的定义。允许零个 vault。
- 新增 vault 的目录不能和任何 vault 的目录相同或互相嵌套，也不能是数据目录或包含数据目录（按解析后的绝对路径、跟随符号链接比较）。
- 每个 vault 必须是自己 git 仓库的顶层目录。目录在别的仓库里面时，服务在该目录里执行 `git init`，不会把写入提交到外层仓库。
- 本机 Docker 把命名卷挂到 `/data`（catalog 和各 vault 目录都在里面），不再挂配置目录。

## 10. 管理接口

### 10.1 形态

管理接口是一个单独的 HTTP 监听，地址由 `OBS_ADMIN_LISTEN` 指定，二进制默认 `off`，端口约定为 6066。默认只允许绑定回环地址（127.0.0.0/8、`::1`、`localhost`），配置成其他地址时服务拒绝启动，除非显式设置 `OBS_ADMIN_ALLOW_PUBLISHED=true`：这时允许非回环地址（容器里要监听 `0.0.0.0`，Docker 才能把端口发布出去），服务在启动时打一条 WARN，说明这个端口只能发布在宿主机的回环地址上。它是独立的 `http.Server`，超时和优雅关闭与主服务一致。管理口不检查 `Host` 和 `Origin`：保护它的是网络位置（只在回环或只发布到宿主机回环）加上凭证。

管理口不对外网开放，从下面两条路进去，都是在本机直接运行 `obs-cli admin ...`：

- 本机 Docker：compose 在容器里设 `OBS_ADMIN_LISTEN=0.0.0.0:6066` 和 `OBS_ADMIN_ALLOW_PUBLISHED=true`，并只发布到宿主机回环：`127.0.0.1:${OBS_ADMIN_PORT:-6066}:6066`，绝不发布到所有网卡。
- k8s：StatefulSet 里 `OBS_ADMIN_LISTEN=127.0.0.1:6066`（不设 `OBS_ADMIN_ALLOW_PUBLISHED`），不放进 Service 和 Ingress，用 `kubectl port-forward pod/obs-srv-0 6066` 访问：port-forward 的终点是 Pod 自己的回环。

风险：`OBS_ADMIN_ALLOW_PUBLISHED=true` 配合把端口发布到所有网卡，会把管理接口暴露给网络，这时只剩管理凭证在保护它：admin key 是 256 位随机生成的密钥，没法猜；账号密码则只靠“1 分钟内 3 次失败封禁 5 分钟”的限流防猜解（对 admin key，这个限流只是不让吵闹的客户端刷满日志和历史）。所以文档、compose 和启动时的警告都要求只发布到宿主机的回环地址。

接口修改的是 catalog：一次操作一个事务，改动和审计行一起提交，调用返回时改动已经生效（第 9 节）。应用失败（例如新 vault 的目录建不出来）时整个操作回滚，错误返回给调用方。不再有配置文件、文件锁和回滚。catalog 在数据目录里：

- 本机 Docker：命名卷挂到 `/data`；可选的种子目录以只读方式挂到 `/etc/obs-srv`（`OBS_SEED`）。
- k8s：PVC 挂到 `/data`；Secret 以只读方式挂到 `/etc/obs-srv` 作为种子（`optional: true`），复制种子的 init container 取消了。
- catalog 文件权限 0600，数据目录只有服务可写；vault 的目录不能是数据目录或包含它，所以 catalog 不会被外部改动的提交流程提交，也不会被 vault 的归档带走。

本机命令（`obs-srv admin-key`、`obs-srv admin-password reset`）直接写同一个 catalog，和服务同时写没有问题（SQLite 写锁串行）。运行用户不是 catalog 文件的属主时拒绝执行，root 也不能在不属于自己的目录里新建 catalog（sudo 之后会留下 root 属主的 `-wal` 文件，服务就写不了了）。命令失败时以非零状态退出，不会打印“已吊销”却没有记录。

管理口有两种凭证：admin 账号（名字加密码，给在终端前的人用）和 admin key（给自动化用）。

**admin 账号**存在 catalog 的 `admin_accounts` 表里（名字、密码的 bcrypt 哈希、是否必须改密码），密码用 bcrypt（cost 12），名字的规则和 user 名一样。**没有默认密码。** 首次启动时，如果管理口已启用、catalog 里没有 admin key 也没有 admin 账号、并且从没创建过初始账号，服务创建账号 `admin`，密码是 `crypto/rand` 生成的随机串（24 个以上 URL 安全字符），标记为必须改密码。catalog 里只存 bcrypt 哈希，同一个事务写审计 `admin-account.initial`。明文只写一次，到 `<数据目录>/initial-admin-password`（0600，先写临时文件再改名；账号提交失败就删掉这个文件；日志只打一条 INFO 写出文件路径）。读取：`docker compose -f deploy/compose/docker-compose.yaml exec obs-srv cat /data/initial-admin-password`，k8s 是 `kubectl exec obs-srv-0 -- cat /data/initial-admin-password`。用 `passwd` 或 `admin-password reset` 改了密码，这个文件就删除。`meta` 里记下已经创建过，之后即使吊销了所有凭证也不会再创建。

登录：`POST /admin/v1/login {name, password}` 返回 `{token, expires_at, must_change_password}`。token 是 `obsadm_` 加 32 字节随机数的 base64url，服务端内存里只留它的哈希，12 小时过期，重启即失效（重新登录就行）。session token 在管理口和 admin key 一样认证，在 `/v1` 和 `/mcp` 上和任何未知 key 一样是 401。密码一律用 bcrypt 比较，名字不存在时也比较一个假哈希，响应时间不暴露账号是否存在。session 还和登录时的密码哈希绑定：账号被删、密码在别处（本机命令）改了，session 立即失效。

强制改密：`must_change_password` 为 true 时，该账号的 session 只能调 `POST /admin/v1/passwd` 和 `GET /admin/v1/whoami`，其余一律 403 `password_change_required`。`POST /admin/v1/passwd {old, new}`：新密码至少 12 个字符（最多 72 字节，bcrypt 的上限），不能等于旧密码（强制改密时旧密码就是初始密码）；成功后清除标志，同一个事务写审计 `admin.passwd`（操作者是账号名），并让该账号的其他 session 失效（当前 session 保留）。只有 session 能调，admin key 没有密码（403）。管理口的编辑 API 同样不能读也不能改 admin 账号，只有这两个端点和本机命令能动凭证。

**admin key** 存在 catalog 的 `admin_keys` 表里（名字、SHA-256、过期时间），过期时间必填，最长 365 天。管理接口不能创建、读取或修改 admin key。admin key 只在管理口认证；普通 key 在管理口是 401；admin key 在主端口和未知 key 一样是 401。

### 10.2 命令

```bash
obs-cli admin vault add recipes --description "和菜谱有关的笔记"
obs-cli admin vault update recipes --description "..."
obs-cli admin vault remove recipes        # 从 catalog 删除 vault 和它的 space；不删数据
obs-cli admin vault list

obs-cli admin space list   --vault recipes
obs-cli admin space add    --vault recipes notes --prefix notes/ [--write allow|flag|registered|deny] [--flag F] \
                           [--registered DIR]... [--git=false] [--search-default=false] [--untrusted] \
                           [--description D] [--commit-prefix P] [--required-field F]... [--stale-days N]
obs-cli admin space update --vault recipes notes [同上，只改给出的项]
obs-cli admin space remove --vault recipes notes       # 笔记不动，归入剩下的区

obs-cli admin user add bot
obs-cli admin user disable bot
obs-cli admin user enable bot
obs-cli admin user list

obs-cli admin key add --user alice --name laptop-agent --vault default --vault recipes [--expires 2027-06-30]
obs-cli admin key bind   --user alice --name laptop-agent --vault recipes
obs-cli admin key unbind --user alice --name laptop-agent --vault recipes
obs-cli admin key scope  --user alice --name laptop-agent --vault recipes (--write SPACE [--write SPACE]... | --read-only | --any)
obs-cli admin key revoke --user alice --name laptop-agent
obs-cli admin key list

obs-cli admin audit [--limit 50] [--before ID]   # 读 catalog 的审计表，新的在前；条目有 id 和可选的 JSON 详情

obs-cli admin login [--url URL]                      # 问账号（默认 admin）和密码，密码不回显；要强制改密就接着问新密码两次
obs-cli admin login --password-stdin [--name N]      # 脚本用：从 stdin 读一行密码
obs-cli admin login --api-key-stdin                  # 保存 admin key（自动化用）
obs-cli admin logout
obs-cli admin passwd                                 # 旧密码一次、新密码两次，都不回显
obs-cli admin whoami                                 # 显示用的是 key 还是账号，以及过期时间
obs-cli admin backup  --vault V [-o FILE]           # git bundle
obs-cli admin archive --vault V [-o FILE]           # tar.gz，含不进 git 的区
obs-cli admin import  --vault V [--force] DIR       # 上传一个 vault 目录，换进这个 vault
obs-cli admin catalog-backup [-o FILE]              # catalog 的一致副本（SQLite 文件）
```

`login` 默认交互：问地址、账号名（默认 `admin`）和密码（`golang.org/x/term`，不回显），调 `login`，如果返回 `must_change_password` 就提示输入两次新密码并调 `passwd`，再用新密码登录一次；成功后把 `admin: {url, api_key}` 写进 obs-cli 的配置（遵循 `XDG_CONFIG_HOME`，权限 0600，原子写；session token 直接存在 `api_key` 里，不再单独写 `.admin.key`；旧配置里的 `api_key_file` 仍可读，同时有 `api_key` 时 `api_key` 优先，重新登录或 logout 时按「仅限配置目录内 `.key` 文件」的规则删除旧文件），默认地址 `http://127.0.0.1:6066`；任何一步失败都什么都不写。`--password-stdin` 给脚本用（账号名用 `--name`，默认 `admin`；账号要强制改密时无法在没有终端时回答，报错退出码 2，什么都不存）；`--api-key-stdin` 保留原来的 admin key 路径。session 过期或失效时：终端里问是否重新登录并接着执行原命令，非终端报错加提示（退出码 2）。环境变量 `OBS_ADMIN_URL`、`OBS_ADMIN_KEY`、`OBS_ADMIN_KEY_FILE` 优先于配置。没登录时：终端里提示是否运行 `login`，非终端报错并给出提示（退出码 2）。明文 http 只允许发往回环地址，其余必须 https。

第一次使用直接 `obs-cli admin login`：新部署的 `admin` 有一个随机的初始密码，写在 `<数据目录>/initial-admin-password` 里，第一次登录就会要求改密，改完文件就删除。风险：改密之前，能读数据目录的本机程序（包括 AI agent）读得到这个文件，所以启动后要立刻改。忘记密码时在服务所在的容器里运行 `obs-srv admin-password reset --name NAME [--data-dir DIR] [--stdin]`：从终端读两次新密码（或用 `--stdin` 读一行），规则和 `passwd` 相同，账号不存在就创建，`must_change_password` 置 false，属主检查与 `admin-key` 相同，写审计 `admin-password.reset`（操作者 `local`），运行中的服务在几秒内接受新密码并使该账号的 session 失效。

admin key 仍可用于自动化，第一个 admin key 在服务所在的容器里用 `obs-srv admin-key gen --name N [--expires 90d|YYYY-MM-DD] [--data-dir DIR]` 创建（`--config` 取消了）：`docker compose exec obs-srv obs-srv admin-key gen --name me`，k8s 用 `kubectl exec obs-srv-0 -- obs-srv admin-key gen --name me`。不要在宿主机用 sudo 运行。

备份走管理接口：`GET /admin/v1/backup?vault=V` 流式返回该 vault 全部 ref 的 git bundle，`GET /admin/v1/archive?vault=V` 返回该 vault 目录的 tar.gz（含 `.git` 和不进 git 的区）。一致性：服务先持有该 vault 的写锁，把快照写到临时文件，释放锁，再把文件发给客户端，所以慢客户端不会阻塞写入，发出去的内容就是快照那一刻的状态。vault 不存在返回 404。每次成功的调用记日志和指标（`op` 为 backup、archive），并写审计（`vault.backup`、`vault.archive`，对象是 vault，带来源地址），`obs-cli admin audit` 能列出；审计写不进去时，调用在发出任何数据之前就失败。审计在快照生成时写入，所以即使客户端随后中途断开，记录也在。快照写在每次调用各自的私有（0700）临时目录里，下载完成、任何失败路径、以及崩溃遗留（下次启动清理）都会删除；每个 vault 同时最多 2 个备份或归档，超出返回 429；下载端 30 秒不读就被断开。

导入走 `POST /admin/v1/import?vault=V[&force=1]`，请求体是 vault 目录的 tar.gz（含隐藏目录和 `.git`）；`obs-cli admin import` 边打包边上传。服务端的处理：vault 必须已在 catalog 里；没有 `force` 时，vault 必须是空的（只有 `.git` 和新仓库自带的 `.gitignore`，并且提交历史为空或只有服务自己的那一次初始提交；笔记全删了但历史还在的 vault 不算空；任何 git 错误都按非空处理），否则 409；解压到 vault 目录旁边同一个卷上的临时目录，检查很严：只允许普通文件和目录，不允许绝对路径和 `..`，不允许任何链接（符号链接、硬链接），不允许重复路径，总字节数和条目数有上限（`OBS_IMPORT_MAX_BYTES` 默认 2 GiB、`OBS_IMPORT_MAX_FILES` 默认 20 万）。路径里除最顶层外不允许再有任何 `.git` 组件（`.GIT`、`git~1`、结尾的点、不可见字符等 git 可能当作 `.git` 的写法都算）：嵌套的仓库会让 git 去执行它 config 里指定的程序（例如 `core.fsmonitor`），所以服务端拒绝（400，指出路径），`obs-cli admin import` 在上传前也拒绝。路径深度最多 64 层，条目数上限把解压时创建的目录也算进去，压缩后的上传体同样有上限；同一时刻整个服务只做一次导入（第二个返回 409），上传 1 分钟没有进展就断开。最顶层的 `.git` 要是目录，保留历史和对象，丢弃它的 config、hooks、`objects/info/alternates` 等（这些能指定要执行的程序），只从原 config 带过来仓库的存储格式（`core.repositoryformatversion`、`extensions.objectformat`、`extensions.refstorage`，其他值和其他任何仓库扩展（例如 partial clone）都拒绝，400），这样 sha256、reftable 仓库仍可读；遗留的 `*.lock` 删除。服务端运行的所有 git 命令还统一关闭 `core.fsmonitor`、子模块递归和 hooks。换入之后做探测（HEAD 能解析、status 能跑），不行就换回旧目录。然后只让这个 vault 停止服务（其他 vault 继续服务）：停后台循环、拿写锁、把旧目录改名、把解压好的目录换进来，没有 `.git` 就 `git init` 并提交，重建索引，恢复服务。任何一步失败都把旧目录换回来，旧 vault 照常服务。带 `force` 且旧目录有内容时，旧目录留在原处旁边，名为 `.<vault>.replaced-<时间>`，响应里写明路径，不自动清理。导入记日志和指标（`op` 为 import），并写审计 `vault.import`。

catalog 备份：`GET /admin/v1/catalog/backup` 流式返回 catalog 的一致副本（服务对 catalog 执行 `VACUUM INTO`，写到数据目录下的私有临时目录，发完删除；不阻塞写入），写审计 `catalog.backup`。文件含 key 和密码的哈希，按机密保管。

`vault list` 对每个 vault 还给出状态：是否就绪、笔记数、磁盘占用、最新提交及其时间。

`key add` 返回 key 明文，只返回这一次。key 的格式是 `obs_` 加 32 字节随机数的 base64url 编码。服务端只存 SHA-256；key 是高熵随机数，不需要慢哈希。

### 10.3 安全措施

| 措施 | 说明 |
|---|---|
| 凭证分离 | admin 账号的 session 和 admin key 只能调管理接口（session token 在 `/v1`、`/mcp` 上是 401），不能通过 `/v1` 或 MCP 访问 vault 的内容，但管理接口里的备份和归档（`backup`、`archive`）会把任何 vault 的全部内容交给它，所以 admin key 实际上能读所有 vault；每一次这样的读取都会进审计（见下）。普通 key 调不了管理接口 |
| admin key 只能在本机生成 | `obs-srv admin-key gen --name N [--expires 90d|YYYY-MM-DD]` 在服务所在的机器或容器里运行，把 `obs_` 加 32 字节随机数的 base64url 编码生成的 key 打印一次，把哈希写进 catalog（同名则替换）；`obs-srv admin-key revoke --name N` 删除。管理接口不能创建、修改、列出 admin key。运行中的服务在约 1 秒内起接受新 key |
| 强制过期 | admin key 必须带过期时间，默认 90 天，最长 365 天（配置校验也检查） |
| 只监听回环地址 | 见 10.1 |
| 审计 | 每次成功的改动是 catalog 审计表里的一行，和改动在同一个事务里提交：管理接口的操作、本机命令（操作者 `local`）、种子导入，以及登录（`admin.login`）、改密（`admin.passwd`、`admin-password.reset`）、初始账号（`admin-account.initial`）、`vault.backup`、`vault.archive`、`vault.import`、`catalog.backup`。`obs-cli admin audit` 列出。失败的尝试（认证失败、校验失败）只进服务日志和指标，不进审计。key 明文、哈希、密码不进审计和日志 |
| catalog 备份 | `obs-cli admin catalog-backup` 取一致副本，只能经管理接口取得并写审计；文件含哈希，按机密保管。恢复：停服务，放到 `<数据目录>/obs-srv.db`，删除 `-wal`、`-shm`，再启动（`docs/deploy.md`） |
| 不能删数据 | 管理接口只能停用 vault。删除数据要在本机手工操作 |
| 限流 | 先验证凭证：合法的 admin key 或 session 即使来自被封禁的地址也一律放行；只有失败的尝试（错误的 bearer、错误的登录）计数，也只有它们在封禁期间得到 429。1 分钟内 3 次失败封禁 5 分钟。完全没带凭证的请求是普通的 401，不计数、不返回 429。封禁期间登录请求不验证密码直接 429（密码可以被猜，封禁必须挡住猜测）。没带任何凭证的请求不计数 |
| 不检查 Host 和 Origin | 管理口不再检查 `Host` 和 `Origin`：保护它的是网络位置和凭证 |
| 初始账号 | `admin` 只在 catalog 里没有任何管理凭证、并且从没创建过时创建一次，随机初始密码只写进 `<数据目录>/initial-admin-password`（0600，不进日志），第一次登录强制改密，改密后文件删除；之后吊销全部凭证也不会再创建 |
| 防猜测 | 密码尝试（登录、`passwd` 的旧密码）在检查之前先计数，成功后退还；bcrypt 同时最多跑 2 个，等待时跟随请求的 context；`127.0.0.0/8` 和 `::1` 共用一个桶；限流表满时新地址的登录按封禁处理；超过 72 字节的密码一律算错 |
| 指标 | `obs_admin_requests_total{op,result}`、`obs_admin_auth_failures_total`、`obs_catalog_changes_total{op,result}` |

`vault remove` 只把 vault 和它的 space 从 catalog 里移除（数据不动，审计详情保留被删的完整定义）；还有 key 绑定它时拒绝，加 `force` 则先解绑；解绑后会有 key 一个 vault 都不剩时拒绝。

剩余风险：任何本机程序或能向该端口发请求的网页都可以用失败的登录触发限流，把登录封锁 5 分钟（admin key 和已有 session 不受影响，本机 `admin-password reset` 也不受影响）；初始密码文件在改密前能被能读数据目录的程序读到。admin key 或 session token 泄露，并且攻击者能访问到回环端口时，他可以给自己签发一个绑定所有 vault 的 key。上面的措施让这件事需要同时满足两个条件，并且一定留下审计记录，但不能完全排除。

此外，admin key 或 session token 泄露，并且攻击者能访问到回环端口时，他可以给自己签发一个绑定所有 vault 的 key，也可以直接用 `backup` 或 `archive` 把所有 vault 的内容下载走。上面的措施让这件事需要同时满足两个条件，并且一定留下审计记录，但不能完全排除。

### 10.4 key 的写范围

默认情况下，key 可以写它绑定的 vault 的所有 space（受 space 规则约束）。写范围让一个 key 在某个 vault 里只能写指定的 space，REST 和 MCP 都由服务端强制，无人值守的 agent 不用信任客户端。

- 数据：`key_vaults.write_spaces`（迁移 2）。NULL 表示不限制（已有的 key 保持原行为）；否则是 space 名的 JSON 数组，`[]` 表示这个 vault 里只读。范围按 key 和 vault 分别设置。
- space 名取自该 vault 的 space，外加根区 `root`（路径不在任何前缀下；如果有前缀为空的 space，用它的名字代替 `root`）。设置时校验：未知名字、重复名字、key 没绑定该 vault 都被拒绝。
- 命令：`key scope`（`--write` 可重复、`--read-only`、`--any`，三者恰好给一个）；`key add` 也接受 `--write` 和 `--read-only`，作用于这次的每个 `--vault`。审计操作名 `key.scope`，详情含 vault 和新范围。
- 语义：space 的写策略仍然叠加生效（范围包含 `flag` 的 space 仍要带 flag，`deny` 的仍是关闭的）。`key unbind` 删除绑定行，所以再绑定回来是不限制的。删除 space 不会改范围，范围里指向已不存在的 space 的名字什么也匹配不到（默认拒绝）。
- 执行点：`vaults.Hub` 选定唯一的 vault 后，把该 key 在这个 vault 的范围放进 context（`auth.WithWriteScope`）；`service.checkApply` 在检查 space 写策略之前，对每个路径（`mv` 的目标也算）检查它所在的 space。任何一项不在范围内，整批被拒（403，信息写明可写的 space），什么都不写。`mv` 引起的链接改写落在范围外的笔记上仍然允许，和现有 space 策略一致。Hub 每次调用都会按当前的 key 重新取范围，所以管理接口的改动对已打开的 MCP 会话下一次调用就生效。
- 可见性：`whoami`、`obs_whoami`、Describe 和 `vault_required` 的错误详情里，每个 vault 带 `write_spaces`（不限制时没有这个字段）。
- 指标：`obs_srv_denied_total{reason="key_scope"}`。

## 11. 存储与运维

- 每个 vault 一套：目录、git 仓库、索引、后台扫描、外部改动提交、git 维护。
- git 作者：名字是 user，邮箱是 `<key 名>@obs-srv.local`。历史接口的返回值增加 `key` 字段。外部改动的作者不变。
- vault 的备份按 vault 做（`backup`、`archive`），catalog 另用 `catalog-backup` 备份；两者都要。
- 从旧版本升级不在原地进行：新部署用旧配置作种子，再对每个 vault 做 `obs-cli admin import --force`，见 catalog 文档第 11 节。

## 12. 可观测

指标（在单独的监听上，见 5.3，不在 API 端口上）：

- 请求计数和延迟增加 `vault` 标签。取值由配置限定，跨 vault 搜索记为 `*`。
- `obs_auth_failures_total{reason}`：`unknown`、`expired`、`disabled`。
- `obs_catalog_changes_total{op,result}`（result 取 ok、invalid、not_found、conflict、apply_error、error）、`obs_catalog_refresh_total{result}`（其他进程的改动被服务读到）。`obs_config_reload_total` 已取消。
- `obs_srv_denied_total{reason="key_scope"}`：key 的写范围拒绝的写入。
- `obs_admin_requests_total{op,result}`、`obs_admin_auth_failures_total`。
- 索引类指标增加 `vault` 标签。

日志：访问日志增加 `user`、`key`、`vault`。从不记录 key 明文。

告警：

| 条件 | 级别 |
|---|---|
| 管理接口出现认证失败 | P2 |
| `obs_catalog_refresh_total{result="error"}` 持续增长超过 1 分钟（取代“配置热加载失败”） | P2 |
| 5 分钟内认证失败超过 20 次 | P3 |
| 任何 vault 未就绪超过 2 分钟 | P1 |

## 13. 测试

- catalog：每条校验规则（在事务里）；种子导入：`callers` 兼容、没有 `vaults` 时的兼容、未知的键被拒绝。
- 认证：未知、过期、禁用都返回 401 且错误信息相同。
- 选择 vault：第 5.2 节表格里的每一行。不存在和未绑定的 vault 返回相同的 403。
- 隔离（两个 vault 的端到端测试）：在一个 vault 写入的笔记，用只绑定另一个 vault 的 key 做搜索、读取、反链、标签、历史都看不到；两个 vault 里相同的路径互不影响。
- 跨 vault 搜索：结果带 `vault`，合并顺序和 `limit` 正确。
- 立即生效：新增 key 后可用；吊销后 401；新增 vault 后可读写；移除后 403 且数据还在；非法的改动被拒绝且什么都没变；本机命令的改动服务在几秒内看到。
- 管理接口：普通 key 被拒；admin key 调不了 `/v1/*`；绑定非回环地址时启动失败；每个命令的结果；审计记录；key 明文不出现在日志、审计和配置里。
- MCP：`vault` 参数、`whoami`、吊销后下一次调用失败。

## 14. 实施顺序

1. 接口契约：`pkg/api` 的类型、请求头、错误码。
2. 服务端：配置和校验、认证、多 vault、选择 vault、`whoami`、跨 vault 搜索、MCP。
3. 改动生效（catalog 快照、本机命令的改动）。
4. 管理接口和 `obs-cli admin`。
5. obs-cli 的 `--vault`、skill、Makefile、部署文档。

第 2 步完成后，单 vault 的部署就可以切换使用；第 3 到 5 步是增量。
