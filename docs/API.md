# HTTP 接口与命令行参数

本项目只有一套 HTTP 接口，Web 页面和脚本调用的是同一批地址。页面和写接口由 Go 应用处理 Basic Auth、session 和 CSRF。SimpRead Webhook 使用账户 token。

## 认证与账户

- 未建立有效 session 时，页面请求返回 `401` 和 `WWW-Authenticate: Basic`，由浏览器显示原生登录弹窗。
- Basic 凭据校验成功后，应用建立 HttpOnly session 和 CSRF token。
- 所有表单写操作需要 `_csrf`。普通用户访问 `/admin/settings` 和 `/admin/users` 返回拒绝。
- 文章、批次、词条、草稿和进度查询按当前账户 owner 过滤。
- `/account` 可创建和撤销当前账户的 SimpRead Webhook token。

## 约定

- 页面类接口返回 HTML，表单类接口成功后以 `303` 重定向回页面，消息通过 `?msg=` 与 `?error=` 传递。
- 除 `/ingest/simpread` 返回 JSON 外，其余数据接口为 JSON 或 HTML。
- 请求体上限：上传与导入为 10 MB，表单类为 8–32 MB。

## 页面

### `GET /`

文章队列首页。

| 查询参数 | 说明 |
|---|---|
| `q` | 按标题或原文链接搜索，最长 200 字 |
| `lib_id` | 只看某个库 |
| `retention` | `active`（默认）/ `archived` / `trash` / `all` |
| `status` | 按处理状态过滤，取值同下方状态表 |
| `page` | 页码，从 1 开始 |
| `per_page` | 每页条数，1–100，默认 20 |
| `batch` | 显示指定批次的进度 |
| `done` | 存在时弹出「全部处理完成」 |
| `msg` / `error` | 顶部提示 |

### `GET /docs/{id}`

文章审核页。包含正文预览、注释词卡片、库打分详情、处理进度、冲突提示（发生冲突时显示「强制覆盖远端」按钮）。

### `GET /libraries`

知识库列表，展示每个库的倍率与档案入口。

### `GET /libraries/{id}/profile`

查看某个库的分类档案（Markdown 原文，可直接编辑）。

### `GET /icons`

图标总览页，开发时用于核对图标是否齐全。

## 导入

### `POST /scan`

扫描 `inbox/` 目录下的 `.md` / `.html` / `.htm` 文件，建批次并开始处理，随后重定向到 `/?batch=<id>`。

无请求体。目录为空时提示「inbox 里没有新文件」。

### `POST /upload`

`multipart/form-data`，字段名 `file`。

只接受 `.md` / `.html` / `.htm`，单文件最大 10 MB。成功后重定向到 `/?batch=<id>`。

### `POST /ingest/simpread`

给简悦 Webhook 用的接口，**返回 JSON**，不重定向。

请求体可以是 JSON，也可以是纯文本/HTML：

| JSON 字段 | 说明 |
|---|---|
| `content` / `html` / `markdown` | 正文，三者取第一个非空的 |
| `title` | 标题，可选 |
| `url` | 原文链接，可选 |

行为：

1. 正文超过 10 MB 返回 413；
2. 写入 `inbox/`，文件名形如 `simpread-20261119-101500-1a2b3c4d.html`；
3. 复用当前正在运行的 `simpread` 批次（没有就新建），并立刻开始处理。

响应示例：

```json
{"ok": true, "file": "simpread-20261119-101500-1a2b3c4d.html", "batch_id": 12}
```

错误响应为 `{"ok": false, "error": "empty content"}` 等，状态码 400 / 413 / 500。

> `X-Ingest-Key` 由 Go 应用直接校验，并映射到对应账户。旧版固定 token 可以通过部署环境变量兼容到指定管理员账户。

## 账户与后台

### `GET /account`

显示当前账户信息，并提供创建或撤销个人 SimpRead Webhook token 的表单。新 token 只在创建成功的响应中显示。

### `GET /admin/settings`

管理员模型配置页。可配置 Provider、Base URL、分类模型、释义模型、API Key 和业务提示词。API Key 在保存时加密。

### `POST /admin/settings/test`

管理员可用当前表单测试分类与释义模型。需要 CSRF 校验，不保存配置。测试可能产生模型调用费用。

### `GET /admin/users`

管理员用户管理页。可创建普通用户、停用或启用账户、重置普通用户密码。

## 审核与写回

这些审核路由供同版本页面调用。更新后须重新加载页面。除预览外，编辑操作先核对文章所属账号并处理草稿，保留原有 CSRF 要求。

| 表单字段 | 含义 |
|---|---|
| `draft_changes` | JSON 数组，无变动时传 `[]`。每项带 ID、Revision、Selected、Explanation 和 Extensions，须保留补充释义。 |
| `confirmed_terms` | 词条 ID 到本次保存后版本号的 JSON 映射。写回时核对完整列表。 |
| `confirmed_library` | 当前已确认的库 ID。改库的目标另传 `library_id`。 |

草稿成功保存后响应头含 `X-Draft-Saved: 1`，仅表示编辑已保存。JSON 模式下草稿版本冲突返回 HTTP 409。旧版全量表单不能替代草稿变更集。具体字段以 [前端提交逻辑](../app/static/kr-bauhaus-20261118/interface.js) 和 [草稿处理](../goapp/draft.go) 为准。

### 审核操作

在路径前加 `POST /docs/{id}`。

| 路径 | 操作 |
|---|---|
| `/save` | 保存草稿，无远端写入。 |
| `/preview` | 通过勾选项和释义表单生成预览 HTML，不入队。 |
| `/terms/add` | 手动添加，传 term。可先传 locate=1 查询命中，再带 location 确认。正文命中添加主词条，释义命中追加补充解释。 |
| `/terms/{termId}/regenerate` | 重新生成一条主释义。 |
| `/terms/{termId}/extension` | 重新生成已有补充释义，传 regenerate=1、word 和 source。新增统一走手动输入。 |
| `/terms/double` | 追加后台倍增任务。 |
| `/library` | 修改本地归类，保留旧库文档。 |
| `/retry` | 重试处理，保留人工修改，不创建远端文档。 |
| `/retention` | retention_status 可选 active、archived、trash。 |
| `/write` | 核验目标与版本后提交后台任务，页面可继续切换。远端冲突可能在入队后才发现。force=1 会覆盖远端修改，仅在人工确认后使用。 |

## 批量

### `POST /docs/batch`

表单字段 `action` 决定动作：

| action | 作用 | 额外字段 |
|---|---|---|
| `archive` | 归档选中文章 | `doc_ids` |
| `trash` | 移入回收站 | `doc_ids` |
| `activate` | 恢复到进行中 | `doc_ids` |
| `purge` | 永久删除本地记录（仅回收站内） | `doc_ids` |
| `retry_failed_active` | 重试所有进行中且失败的文章 | 无 |

可附带 `q` / `lib_id` / `retention` / `page` / `per_page` / `status`，用于操作后跳回原视图。

## 库设置

### `POST /libraries/{id}`

修改该库的候选词倍率。表单字段 `multiplier`，取值范围 0.5–2.0。

### `POST /libraries/{id}/profile`

保存该库的分类档案。表单字段 `content`，内容是完整 Markdown，会直接覆盖 `profiles/<库名>.md`，并递增档案版本号。

## 进度

### `GET /api/progress`

返回当前批次进度与待写回数量，供页面轮询。

| 查询参数 | 说明 |
|---|---|
| `batch` | 指定批次 ID；不传则取最新批次 |

响应示例：

```json
{
  "writes": 0,
  "batch": {
    "id": 12,
    "status": "running",
    "total": 8,
    "done": 5,
    "pct": 62,
    "current": {"title": "示例文章", "stage_detail": "3/9 路径依赖", "stage_pct": 63}
  }
}
```

没有批次时返回 `{"batch": null, "writes": 0}`。

`done` 的统计口径是「已到达终态」的文章数，包含 `terms_ready`、`pending_class`、`failed`、`written`。

## 其他

### `GET /healthz`

返回纯文本 `ok`，用于探活。

### `GET /sw.js`

返回一段注销 Service Worker 的脚本，用于清理旧版本遗留的缓存。

### `GET /img?u=<图片地址>&r=<所属文章>&view=queue`

图片代理。用于把文章里的外部图片取回来展示，可选生成本地缩略图缓存。只接受 `http` / `https` 且带主机名的地址。

### `GET /static/*`

静态资源：样式、图标、印章、字体。

## 命令行参数

```
knowledge-relay [参数]
```

| 参数 | 默认 | 说明 |
|---|---|---|
| `-addr` | `:8011` | 监听地址 |
| `-root` | `/opt/knowledge-relay` | 配置、数据和静态文件的根目录。模板相对于工作目录 |
| `-check <路径>` | 空 | 只做数据库迁移检查：补列、`quick_check`、输出各表计数 |
| `-reset-password-user <用户名>` | 空 | 仅支持已有管理员，从标准输入读取新密码，撤销该用户旧会话 |
| `-check-yuque` | `false` | 用当前配置读取第一个库的目录，验证语雀通道是否可用 |
| `-reflow-doc <id>` | `0` | 重排指定文章正文的换行（用于修正 HTML 导入的长段落） |
| `-reflow-force` | `false` | 配合 `-reflow-doc`，未指定时只做 dry-run |

示例：

```bash
# 常规启动
./knowledge-relay -addr 127.0.0.1:8010 -root /opt/knowledge-relay

# 迁移前先检查数据库
./knowledge-relay -root /opt/knowledge-relay -check /opt/knowledge-relay/data/upgrade-check.db

# 验证语雀凭据与目录权限
./knowledge-relay -root /opt/knowledge-relay -check-yuque

# 先看换行重排差异，再真正写入
./knowledge-relay -root /opt/knowledge-relay -reflow-doc 12
./knowledge-relay -root /opt/knowledge-relay -reflow-doc 12 -reflow-force
```

> 程序按相对路径读取 `templates/`，因此**工作目录必须是 `goapp/`**（systemd 的 `WorkingDirectory` 或手动 `cd goapp` 都行）。

## 环境变量

读取 `.env`（若存在），已存在的环境变量优先。

| 变量 | 覆盖的配置项 |
|---|---|
| `YUQUE_TOKEN` | `yuque.token` |
| `YUQUE_SESSION` | `yuque.session` |
| `YUQUE_CTOKEN` | `yuque.ctoken` |
| `LLM_API_KEY` | `llm.api_key` |
| `EXPLAIN_PROXY` | `explain.proxy` |
| `GITHUB_TOKEN` | 备份功能使用的 GitHub 令牌 |

`YUQUE_SESSION` 与 `YUQUE_CTOKEN` 是可选的网页端会话凭据，只有在使用网页通道时才需要。
