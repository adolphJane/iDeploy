# iDeploy

iDeploy 是面向 macOS 的单用户 Docker 交付与远程运维桌面应用。桌面界面使用 SwiftUI，业务核心使用 Go，并具备 SQLite、持久化 Job Runner，以及可执行的 Docker 发布与回滚闭环。

## 当前发布流程

`选择项目 → 构建镜像 → 推送镜像仓库 → 服务器拉取镜像 → 创建或更新容器 / Compose → 健康检查 → 发布记录 → 回滚`

- 支持本地目录，以及通过本机 Git Credential Helper 或 SSH Agent 访问的 Git 项目；
- 单容器发布使用项目 Dockerfile 和目标镜像，运行端口与重启策略保存在部署配置中；端口可只填写外部端口，发布时会根据 Dockerfile 的 `EXPOSE` 自动补全内部端口；
- Compose 发布要求 `image` 使用 `${IMAGE_TAG}`，发布时保存 Compose 快照以保证历史版本可重放；
- Harbor / OCI 用户名保存在 SQLite，密码或 Token 保存在 macOS Keychain；
- 部署页支持同一项目的开发和正式环境。两套环境分别选服务器、访问入口、数据库和发布版本。
- “数据库”页可使用独立的只读 PostgreSQL、MySQL / MariaDB 账号查看远程 Schema、表、字段、索引和受限分页数据；连接密码仅保存在 macOS Keychain；
- 镜像仓库登录通过标准输入完成，不把密码写入任务参数或命令行；
- 可配置 iDeploy 专用 BuildKit Builder，将 Docker Hub、GHCR 等基础镜像统一映射到 Harbor Proxy Cache；MCP 发布自动继承全局代理策略；
- MCP 支持幂等配置更新、项目验证、部署配置克隆、发布前检查，以及失败版本按原版本重建或复用已推送 Digest 继续部署；
- 单容器在服务端按 Digest 拉取和校验，再以本地版本 Tag 启动，兼顾确定性发布与可读的 `docker ps` 镜像名称；
- 发布与回滚由服务器级互斥任务执行，完成后核对 Docker 运行状态和容器健康检查。

## 开发与正式环境

在「部署」页编辑已有部署，将默认环境归入开发或正式环境。随后在「部署配置」中添加另一环境，使用另一台服务器。已有发布记录随原部署保留。使用「发布新版本」菜单选择发布目标，使用「发布记录」旁的环境菜单查看两套独立历史。共享工作区应先升级 iDeploy 客户端和共享服务。

在「数据库」页给连接指定环境，然后在应用部署表单绑定同环境连接。发布预检从应用服务器检查数据库 TCP 端口。绑定后的单容器获得 `IDEPLOY_DATABASE_HOST`、`IDEPLOY_DATABASE_PORT` 和 `IDEPLOY_DATABASE_NAME`，应用账号和密码通过该部署的环境变量配置。Compose 若配置了运行文件，可以在其中引用相同的变量。应用凭据通过各环境的秘密环境变量保存。

### 将开发版本发布到正式环境

开发环境有已验证的成功版本，且版本高于正式环境时，可以从部署详情点击「发布到正式环境」。正式环境首发同样可用。正式服务器必须配置就绪的应用入口。在正式部署的「域名与访问」添加路径并保存草稿即可准备首发，两套环境可以使用不同域名，应用路径须一致。旧镜像如果在构建时写入了路径，沿用这一约束可保证静态资源和路由正常。

发布沿用开发版本的镜像 Digest 和版本号，独立记录正式环境的发布与回滚。正式 Compose 部署需在「部署配置」填写项目内的运行文件相对路径，例如 `deploy/compose.production.yml`。运行文件声明与制品一一对应的服务及镜像仓库，端口、网络、挂载和环境变量使用正式配置。绑定挂载填目标服务器上的绝对路径，项目自己的数据库账号使用环境变量中的钥匙串秘密。运行文件须自包含，引用 Compose configs 或 secrets 时使用正式服务器上的外部资源。模板示例：

```yaml
services:
  api:
    image: registry.example.com/team/api:${IMAGE_TAG}
    ports: ["127.0.0.1:18080:8080"]
    environment:
      DB_HOST: ${IDEPLOY_DATABASE_HOST:?请选择正式数据库}
      DB_PASSWORD: ${APP_DB_PASSWORD:?请配置正式环境应用密码}
```

从数据库列表上方进入「管理数据库实例」，可以在各自的服务器部署 PostgreSQL 17 或 MySQL 8.4。实例使用私网监听地址和 Docker 持久卷，初始化时创建业务库及独立应用账号。实例配置与备份目录由发起操作的桌面管理，逻辑备份保存到该服务器用户目录下的 `.ideploy/databases/<实例 ID>/backups/`。恢复目标为同服务器、同环境、同引擎版本和同库名的新实例，还需使用相同的应用账号。应用回滚与数据库恢复分别提交。支撑引擎初始化和挂载的官方说明见 [PostgreSQL 镜像说明](https://hub.docker.com/_/postgres) 与 [MySQL 镜像说明](https://hub.docker.com/_/mysql)。

## 基础服务

在主侧栏的「基础服务」选择「从模板部署」，可创建 PostgreSQL、MySQL、Redis、单节点 Kafka 或 Nacos。也可登记已有 Redis、Kafka 和 Nacos，Kafka 支持填写多个 Broker。服务器详情显示本机承载的服务，提供 Docker Engine 与 Compose 检测及安装入口。服务的安装、连接检测和重启由后台任务执行。基础服务拉取复用构建代理规则，代理地址保留模板固定 Digest。

- **数据库**在实例就绪后使用「添加浏览连接」，在数据库页显示「自部署」并可返回实例详情。手工连接可标注来源。Nacos 使用同环境的专用 PostgreSQL 空库，数据库账号需能创建表。
- **从容器登记**在「服务器 → Docker 与基础服务 → 从容器添加」选择正在运行的 Redis、Kafka、Nacos、PostgreSQL 或 ZooKeeper 容器。登记表单预填容器名称、服务器和能识别的发布地址，确认部署环境后保存。登记记录也会出现在「基础服务」。PostgreSQL 实例详情可添加自部署数据库连接。ZooKeeper 可保存无需认证的连接，或登记已有 Digest 凭据，客户端端口检测支持填写 CA 证书的 TLS 连接。共享工作区同步这两类登记需要支持 API v5 的共享服务。
- **应用账号**先在服务详情添加。自建设施通过「应用配置」创建账号及授权，再在「部署 → 关联服务」选择同环境实例和账号。自建 Kafka 使用 TLS 与 SCRAM-SHA-512，可填写逗号分隔的 Topic 和消费组，组名后可加 `*` 表示前缀匹配。
- **运行配置**默认为 `REDIS_HOST`、`KAFKA_BOOTSTRAP_SERVERS`、`NACOS_SERVER_ADDR` 等变量，并可修改前缀或逐项映射。Compose 需在各环境的运行文件中通过 `${KAFKA_BOOTSTRAP_SERVERS}` 等占位符映射至实际容器。Kafka 客户端可使用 `KAFKA_SASL_JAAS_CONFIG` 和 Base64 编码的 `KAFKA_CA_PEM_BASE64` 配置认证与信任链。Dante Cloud 的 Nacos 配置可将 Binder 地址映射到 `KAFKA_BOOTSTRAP_SERVERS`，将 Nacos 地址和 Namespace 映射到该项目的 `ALIBABA_*` 变量。为 Dante Cloud 启用的 Topic 配置应用 ACL 后，在 Binder 中关闭自动建 Topic 和自动增加分区。
- **共享工作区**在共享服务和客户端升级后同步实例、节点、账号与绑定。配置数据使用现有工作区同步，账号和运行快照通过加密凭据通道同步。正式晋级使用正式环境的服务快照，历史回滚按对应发布的服务配置检查依赖。

## Dockerfile 智能生成

- 项目详情页可用内置模板为 Node.js、Go、Python、Maven / Gradle 项目生成 Dockerfile；
- 未识别的项目可在“设置”中配置 DeepSeek API Key，再选择 DeepSeek 生成草案；
- 模型只接收受限的项目清单摘要，敏感字段会脱敏；生成结果必须在应用内预览、编辑并确认后才会写入；
- 已存在的 Dockerfile 不会被覆盖，DeepSeek 不可用时仍可使用内置模板或手动配置。

## 技术栈

- SwiftUI + AppKit（macOS 原生窗口、导航、表单和菜单栏）；
- Go；
- 当前用户专属 Unix Socket 连接 SwiftUI 与 Go Runtime；
- SQLite WAL；
- macOS 系统菜单栏与后台生命周期。
- 可在设置中启用 macOS 登录后启动；启动后菜单栏驻留，本机 MCP 客户端可直接调用发布 Runtime。

## 本地开发

环境要求：Go 1.25+、Xcode 及其命令行工具、Docker、Git 和 SSH。

```bash
bash build/darwin/build-native.sh package
open bin/iDeploy.app
```

运行 `bash build/darwin/build-native.sh universal` 可生成 arm64 与 Intel 通用应用包。原生构建需要 Go 和 Xcode。

在 macOS 上需要调试打包后的应用时，生成本地 `.app`：

```bash
bash build/darwin/build-native.sh universal
open bin/iDeploy.app
```

这会在本机编译 arm64 与 Intel 通用版本并生成 `bin/iDeploy.app`，不需要触发 GitHub Actions。

## 终端调用

安装 `iDeploy.app` 后，在应用的“设置 → 终端集成”中安装 `ideploy` 命令。命令行与桌面端共享项目、服务器、镜像仓库、部署记录和 macOS Keychain 凭据：桌面端运行时通过当前用户专属的 Unix Socket 请求桌面后台执行；桌面端未运行时由 CLI 无界面执行。

```bash
ideploy doctor
ideploy deployment list --json
ideploy deployment publish <deployment-id> \
  --registry <registry-id> \
  --version v1.2.3 \
  --wait \
  --json
```

`--json` 始终返回 `{ "ok": ..., "data": ... }` 或 `{ "ok": false, "code": ..., "error": ... }`，适合其他应用读取。发布、回滚和运维命令默认等待任务结束并用退出码表示最终结果；`--no-wait` 需要 `iDeploy.app` 正在运行，以确保后台任务拥有持续运行的执行器。完整命令见 [`docs/CLI.md`](docs/CLI.md)。

## AI / MCP 调用

iDeploy 同一二进制内置 stdio MCP Server。安装终端命令后，本机 Codex 或其他支持 MCP 的 AI 客户端可以直接调用结构化的查询、发布、回滚、启停和任务工具：

```bash
codex mcp add ideploy -- /usr/local/bin/ideploy mcp
codex mcp list
```

MCP 与 CLI 共享 Runtime Broker：桌面端运行时通过 Unix Socket 执行，桌面端未运行时为单次同步调用启动 Headless Runtime。服务不监听网络端口，也不会向 AI 返回 Registry、SSH 或 Keychain 凭据。工具清单、配置和安全边界见 [`docs/MCP.md`](docs/MCP.md)。

## 验证

```bash
go test -tags native ./...
bash build/darwin/build-native.sh universal
codesign --verify --deep --strict bin/iDeploy.app
```

## GitHub Releases 自动打包

工作流：`.github/workflows/release.yml`。发布任务使用 GitHub 自动提供的 `GITHUB_TOKEN` 创建 Release，并需要一次性配置 `SPARKLE_ED25519_PRIVATE_KEY` Actions Secret 来签名更新包。仓库需允许 GitHub Actions 运行；组织策略不能禁止该任务的 `contents: write` 权限。完整设置见 [自动更新发布说明](docs/AUTO_UPDATE.md)。

先将代码合并/推送到 `main`，再为需要发布的提交创建新标签：

```bash
git switch main
git pull --ff-only
git tag -a v0.2.0 -m "Release v0.2.0"
git push origin v0.2.0
```

推送版本标签后，Actions 自动测试并构建 macOS 13+ Universal 应用（arm64 + Intel x86_64），创建 DMG 安装镜像和 Sparkle 更新 ZIP，并校验两者的 SHA256。Release 附件包括 `iDeploy-v0.2.0-macos-universal.dmg`、`iDeploy-v0.2.0-macos-universal.zip`、`SHA256SUMS.txt` 和签名的 `appcast.xml`。DMG 可将应用拖到 Applications；ZIP 供应用内更新器使用。`v0.2.1-beta.1` 等带后缀的标签自动标记为预发布，不会通过正式版更新源推送；已有 Release 不覆盖，请使用新版本标签。

应用显示版本由标签注入，Info.plist 的 `CFBundleShortVersionString` 使用对应的三段数字版本，`CFBundleVersion` 使用递增的发布构建号。未经过 Apple Developer ID 签名和公证，macOS 可能拦截首次启动；仅在确认下载来源及校验值后按系统安全提示处理，不要关闭全局安全保护。凭据存储当前依赖 macOS 钥匙串，因此暂不发布 Windows/Linux 安装包。

按需触发构建、不发布：进入 **Actions → Release macOS → Run workflow**，填写测试版本（默认 `v0.0.0-test`）。完成后从该运行的 Artifacts 下载 `macos-release`，其中包含 DMG、ZIP、校验文件和 appcast（保留 14 天）。普通代码推送不会触发发布工作流。

注意：这里的标签是 **iDeploy 应用版本**，不是应用内管理的部署项目版本。首次安装带 Sparkle 的版本仍需手动完成；之后可在“设置 → 自动检测更新”控制是否每次启动检查。关闭后仍可手动检查并下载；开启时 Sparkle 会验证更新包，并在应用退出时安装已下载的更新。更新源必须允许未登录的应用访问。

## 目录结构

- `macos/Sources`：SwiftUI 原生窗口和功能页面；
- `main.go`：Go 后台、CLI 和 MCP 入口；
- `native_call.go`：原生界面与 Go 服务之间的调用桥；
- `systemservice.go`：桌面服务接口；
- `internal/job`：SQLite 持久化任务队列；
- `internal/platform`：数据库和本地路径基础设施；
- `migrations`：数据库迁移；
- `cli.go`、`cli_control.go`：终端命令及本地控制通道；
- `mcp.go`：stdio MCP Server、工具 Schema 与业务请求映射；
- `runtime_broker.go`：CLI 与 MCP 共用的桌面/Headless Runtime 调度；
- `docs/PROJECT_PLAN.md`：产品与工程总体规划。

应用数据默认保存在 `~/Library/Application Support/iDeploy/`，日志保存在 `~/Library/Logs/iDeploy/`。
