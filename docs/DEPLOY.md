# 部署示例：systemd + Nginx

以下示例基于 Ubuntu 24.04。命令和配置中的**域名、路径、账号都是占位值**，请替换成你自己的。

> 当前版本由 Go 应用统一处理 Basic Auth、session、CSRF 和 Webhook token。不要再在 Nginx 叠加第二套 `auth_basic`，否则普通用户和管理员账户会出现两层密码冲突。

## 1. 准备目录与用户

建议用非 root 的独立用户运行：

```bash
sudo useradd --system --create-home --shell /usr/sbin/nologin relay
sudo mkdir -p /opt/knowledge-relay/{data,inbox,archive,profiles,logs}
sudo chown -R relay:relay /opt/knowledge-relay
```

## 2. 获取代码并编译

在任意有 Go 环境的机器上编译，或者直接在服务器上编译：

```bash
cd /opt/knowledge-relay
sudo -u relay git clone https://github.com/2205527816/yuque-knowledge-relay.git src
cd src/goapp
CGO_ENABLED=0 go build -trimpath -o /opt/knowledge-relay/knowledge-relay .
```

如果服务器上没装 Go，也可以本地交叉编译后上传：

```bash
# 在本地执行（示例为 Linux x86_64）
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o knowledge-relay .
scp knowledge-relay user@服务器:/opt/knowledge-relay/
```

## 3. 放置配置与档案

```bash
sudo -u relay cp /opt/knowledge-relay/src/config.example.yaml /opt/knowledge-relay/config.yaml
sudo -u relay cp -r /opt/knowledge-relay/src/profiles/. /opt/knowledge-relay/profiles/
sudo -u relay cp -r /opt/knowledge-relay/src/app /opt/knowledge-relay/app     # 静态资源
```

> 模板按相对路径读取，服务的工作目录必须是**含 `templates/` 的目录**。下面 systemd 示例把工作目录设为 `src/goapp`，直接用仓库里的模板，省去复制。

创建密钥文件：

```bash
sudo -u relay tee /opt/knowledge-relay/.env >/dev/null <<'EOF'
YUQUE_TOKEN=你的语雀Token
LLM_API_KEY=你的模型密钥
EOF
sudo chmod 600 /opt/knowledge-relay/.env
sudo chown relay:relay /opt/knowledge-relay/.env
```

先填写真实语雀库位置，再启动服务。库表为空时才会从配置导入库位置，重启不会覆盖已有记录。首次启动前须同时设置第 5 节的管理员名和密码。运行中的环境变量优先于 `.env`，本地配置、数据库和密钥均需私下保管。

## 4. systemd 服务

创建 `/etc/systemd/system/knowledge-relay.service`：

```ini
[Unit]
Description=Yuque Knowledge Relay
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=relay
Group=relay
WorkingDirectory=/opt/knowledge-relay/src/goapp
Environment="TZ=Asia/Shanghai"
EnvironmentFile=/opt/knowledge-relay/.env
ExecStart=/opt/knowledge-relay/knowledge-relay -addr 127.0.0.1:8010 -root /opt/knowledge-relay
Restart=on-failure
RestartSec=5

# 基础加固：只允许写自己的数据目录
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/opt/knowledge-relay

[Install]
WantedBy=multi-user.target
```

启用并启动：

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now knowledge-relay
sudo systemctl status knowledge-relay --no-pager
curl -fsS http://127.0.0.1:8010/healthz
```

输出 `ok` 就说明服务已起来。

**只监听 `127.0.0.1`**：对外访问全部经过 Nginx，不要改成 `0.0.0.0`。

## 5. Nginx 反向代理与认证

Nginx 只负责 HTTPS、反向代理和必要的请求头透传。Basic Auth 由 Go 应用处理。

### 5.1 反向代理示例

```nginx
server {
    listen 443 ssl http2;
    server_name relay.example.com;

    location / {
        proxy_pass http://127.0.0.1:8010;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header Authorization $http_authorization;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 120s;
    }
}
```

不要在同一个 location 中设置 `auth_basic`。浏览器的 Basic challenge、账户校验和 session 建立必须由 Go 应用完成。

### 5.2 环境变量

至少配置以下值，并把实际 `.env` 文件设置为仅服务用户可读。

```text
KB_ADMIN_USERNAME=admin
KB_ADMIN_PASSWORD=替换为独立强密码
KB_CONFIG_ENCRYPTION_KEY=替换为32字节随机值的Base64编码
KB_COOKIE_SECURE=true
```

使用 `openssl rand -base64 32` 在本机生成加密密钥。安全保存，替换或遗失后已保存的密文可能无法读取。

可选的 `KB_BASIC_AUTH_USERNAME`、`KB_BASIC_AUTH_PASSWORD` 用于把浏览器弹窗凭据与数据库管理员密码分离。`KB_LEGACY_INGEST_KEY` 和 `KB_LEGACY_INGEST_USER` 只用于迁移旧 SimpRead 脚本。两者需成对配置，未指定归属用户的旧密钥会被拒绝。

### 5.3 HTTPS

使用正式证书或 Cloudflare Tunnel 提供 HTTPS。生产环境设置 `KB_COOKIE_SECURE=true`，不要通过明文 HTTP 传输 session Cookie 或 Webhook token。

### 5.4 SimpRead Webhook

管理员登录 `/account` 创建个人 token，把它放入请求头 `X-Ingest-Key`。应用会根据 token 把文章归属到对应账户。公共用户脚本只保留 endpoint 和本地占位符，真实 token 不提交到仓库。

## 6. 防火墙

```bash
sudo ufw allow 80,443/tcp
sudo ufw deny 8010/tcp      # 确保后端端口不对外
sudo ufw enable
```

## 7. 备份

需要备份的只有两个目录：

```bash
# 数据库（含所有文章、词条、状态）
/opt/knowledge-relay/data/
# 分类档案
/opt/knowledge-relay/profiles/
```

`.env` 与 `config.yaml` 也建议单独保管，但**不要**和备份放在同一个公开位置。

SQLite 使用 WAL 模式，在线备份请用 SQLite 自带命令，不要直接拷贝正在写入的 `.db` 文件：

```bash
sqlite3 /opt/knowledge-relay/data/kb.db ".backup /backup/kb-$(date +%F).db"
```

## 8. 升级

先读[版本差异](../CHANGELOG.md)。等待导入、倍增和写回任务完成。备份数据库、程序、配置、已编辑档案及静态目录，并在独立目录保留原版模板。使用 SQLite 的备份接口生成可丢弃副本，`-check` 会直接迁移指定文件。

```bash
cd /opt/knowledge-relay/src
sudo -u relay git pull --ff-only
cd goapp
sudo -u relay bash -c 'CGO_ENABLED=0 go build -trimpath -o /opt/knowledge-relay/knowledge-relay.new .'
sudo -u relay sqlite3 /opt/knowledge-relay/data/kb.db ".backup /opt/knowledge-relay/data/upgrade-check.db"
sudo -u relay /opt/knowledge-relay/knowledge-relay.new -root /opt/knowledge-relay -check /opt/knowledge-relay/data/upgrade-check.db
```

检查 `quick_check=ok` 和文章计数。对比并合并自定义分类档案，再安排切换。任一步骤报错应停止并核对。

```bash
sudo systemctl stop knowledge-relay
sudo -u relay cp -r /opt/knowledge-relay/src/app/static/. /opt/knowledge-relay/app/static/
sudo mv /opt/knowledge-relay/knowledge-relay.new /opt/knowledge-relay/knowledge-relay
sudo systemctl start knowledge-relay
curl -fsS http://127.0.0.1:8010/healthz
```

同步刷新审核页，核对登录、分类、草稿、预览与写回状态。只有确认信息完整的写回任务才会自动恢复。失败时成套恢复上个版本与对应备份，保护升级期间新增的数据。

## 9. 排错

| 现象 | 排查方向 |
|---|---|
| 启动即退出，提示读 config.yaml 失败 | `-root` 是否指向包含 `config.yaml` 的目录 |
| 启动即退出，提示加载模板失败 | 工作目录是否包含 `templates/`（需在 `goapp/` 下启动） |
| 页面 502 | 后端是否在跑：`systemctl status`、`curl 127.0.0.1:8010/healthz` |
| 简悦推送 401 | Nginx 里的 `X-Ingest-Key` 与简悦配置是否一致 |
| 分类总是进待定 | 档案是否存在、模型是否可用、阈值是否过高 |
| 写回提示冲突 | 语雀里是否手改过正文；确认后可强制覆盖 |
| 图片不显示 | 图片代理是否需要出网、源站是否防盗链 |

日志：

```bash
sudo journalctl -u knowledge-relay -f
```
