# 更新文档

# **Forest Go Runtime**

## 入口分组升级

PostgreSQL 常规更新会检查并关联原有业务分组，保留未接管的规则范围和现有路由模式。手动反馈改为独立人工名单，更新会解除名单成员原有的业务分组关系及其绑定。移出后按现行直发规则或节点默认地址下发。请先备份站库，并阅读[入口管理、预检与回退](entry-members.md)。可用 `FOREST_ENTRY_UPGRADE=skip ./update.sh` 暂缓历史成员转换。首次更新先安装兼容的空表和字段，再单独提交成员转换，避免批量回填时长期阻塞读取。成员转换失败时，空结构和此前成功的普通 SQL 更新仍会保留。

手动反馈保留故障自动细分和人工触发，不自动接收或晋级。上线前核对自动处理总开关、监控探针和同检测端口的健康空闲全站兼容 IP。满足这些条件的反馈组会按现有故障证据和限频执行，子组继续支持细分。系统不自动绑定探针或修改备用 IP 的兼容设置。操作及回切见[反馈组故障处理](entry-members.md#反馈组故障处理)。

## 普通更新

直接执行：

```bash
./update.sh
```

如果你更习惯交互式编号菜单，也可以直接运行：

```bash
./menu.sh
```

如果你想在系统里直接输入 `forest`：

```bash
./scripts/appctl install-link
forest
```

说明：

- 不要求系统预装 Go
- 如果服务器里没有 Go，更新脚本会自动下载本地工具链到项目目录 `.local/go`

如果这次更新前你要修改 PostgreSQL 配置：

```bash
./scripts/appctl prompt-db
./update.sh
```

如果你想强制 `./update.sh` 先弹出 PostgreSQL 配置步骤：

```bash
FORCE_INTERACTIVE_DB_CONFIG=1 ./update.sh
```

## 旧 PHP + MySQL 首次升级

先不要删旧站点目录里的 legacy `.env`。

然后直接执行：

```bash
./update.sh
```

会自动做这些事：

- 读取旧 MySQL 源库配置
- 如果 PostgreSQL 目标还没配，提示你填写 PostgreSQL
- 初始化 PostgreSQL 表结构
- 自动执行一次 MySQL -> PostgreSQL 数据迁移
- 构建新的 Go 程序

注意：

- 旧 MySQL 连接信息不用手填，直接从 legacy `.env` 读取
- 你真正要确认的是新的 PostgreSQL 目标库
- 目标 PostgreSQL 最好是空库

如果旧 PHP 项目和当前 Go 仓库不在同一个目录，可以直接指定旧目录路径走安装迁移：

```bash
./init.sh /path/to/legacy-project
./scripts/appctl install-legacy /path/to/legacy-project
```

这个场景下需要的旧文件只有：

- 必须：`旧目录/.env`
- 可选：旧目录中的主配置 PHP 文件

## 手动迁移命令

如果你想先迁移，再更新：

```bash
./scripts/appctl migrate-mysql
./update.sh
```

## 更新后检查

```bash
./scripts/appctl doctor
curl -fsS http://127.0.0.1:8080/readyz
curl -fsS http://127.0.0.1:8080/monitor/api/stats
tail -f go-api/run/forest.log
```

重点看：

- `postgres_configured=true`
- `/readyz` 返回 `200`
- `/monitor/api/stats` 里 `status=running`

## 旧配置说明

第一次生成 `.env.go` 时，会把 legacy `.env` 里这些共享配置带过来：

- `APP_KEY`
- `APP_URL`
- `ADMIN_EMAIL`
- `ADMIN_PASSWORD`
- 邮件相关配置

所以第一次升级时，旧 `.env` 先别删。

## 相关文档

- 安装文档：`docs/install.md`
- 单机命令总览：`docs/pg-single-command.md`
- 宝塔单机部署：`docs/baota-go-single-machine.md`
- 上线检查：`docs/go-live-checklist.md`
