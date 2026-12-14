# 语雀知识库中转站（yuque-knowledge-relay）

把网页文章自动归类到你自己的语雀知识库，并为其中值得解释的名词生成注释草稿；人工确认后，按固定排版规则写回语雀。

**导入 → 本地分类与公式核对 → 生成注释 → 人工审核 → 点击写回 → 后台写入语雀**

> **v1.1.0** · 2026-12-14 · MIT · Go 1.27
>
> [更新记录与升级注意事项](CHANGELOG.md) · [二期设计与后续计划](docs/PHASE2.md) · [验收记录](docs/VERIFICATION.md) · [工作台离线演示](docs/phase2-demo-v3.html)

导入、重试和改分类只修改本地记录。点「写回语雀」才会提交外部写入任务。旧库的文档会保留。升级前请先备份数据库、配置和分类档案，更新后重新加载审核页。

---

## 这个工具解决什么问题

如果你用「稍后读」类工具（例如简悦 SimpRead）收集文章，再手工搬进语雀，通常会遇到三件麻烦事：

1. **分库靠人脑**：十几个库，每篇文章都要想「这该放哪」，容易犹豫、也容易放错。
2. **名词注释靠手工**：读专业文章时想给术语加注解，要一个个查、一个个写，很费时间。
3. **格式容易乱**：手工在正文里加粗、在段后写解释，稍不注意就破坏原文排版。

本工具把这三件事变成一条流水线：AI 只负责「判断和建议」，最终是否写回、写哪些词，仍然由你在网页上勾选确认。

## 适合谁

- 用语雀做长期知识库，库很多、分类边界细的人。
- 习惯用浏览器阅读并保存长文，愿意花几分钟审核注释的人。
- 想自己部署、自己掌控数据的人（文章、释义、状态都存在本地 SQLite）。

## 不适合谁

- 想全自动、不审核就写回的人。写回会改动你在语雀里的正文，本项目刻意保留人工确认这一步。
- 没有语雀账号或不愿配置语雀 API Token 的人。
- 需要完整团队审计、细粒度组织权限或高并发协作的场景。本项目提供账户和管理员后台，但仍建议按部署规模补充审计与运维监控。

---

## 处理流程

```mermaid
flowchart TD
    A[简悦导出 / 网页上传 / Webhook 推送] --> B[解析与去重<br/>标题·原文链接·正文·字数 U]
    B --> C{按原文链接或<br/>正文哈希判重}
    C -->|已存在| Z[跳过，不重复建档]
    C -->|新文章| D[写入本地库，状态 imported]
    D --> E{公式可核对？}
    E -->|否| F[公式待核对，暂停审核与写回]
    E -->|是| G[先判中类，再选库，低置信度留待归类]
    G --> H[抽取候选词，直查释义或由模型生成]
    H --> I[本地审核与草稿保存]
    I -->|倍增| J[后台追加候选词，完成后排至队尾]
    J --> I
    I -->|点击写回| K[固定目标与勾选内容，后台处理]
    K --> L{目标文档是否存在？}
    L -->|否| M[用审核后的完整正文建档]
    L -->|是| N{远端正文可安全更新？}
    N -->|否| O[暂停并提示人工核对]
    N -->|是| P[复用文档并按需更新]
    M --> Q[回读并记录结果，有新草稿时保留待审]
    P --> Q
```

更细的字段、状态机与分支见 [docs/PIPELINE.md](docs/PIPELINE.md)。

---

## 主要界面

下列截图展示早期界面。新版审核操作和升级差异见[更新记录](CHANGELOG.md)。

### 文章队列

![文章队列](docs/screenshots/queue.png)

列表展示标题、所属库与得分、阅读字数、候选词勾选数、处理状态和保留状态；顶部是导入区与批次进度，下面是筛选、批量操作和分页。

### 文章审核

![文章审核](docs/screenshots/review.png)

左边是套用排版规则后的正文预览（被选中的注释词会高亮，段后显示引用块），右边是注释词卡片：勾选、修改释义、重新生成、手动加词。中间那条把手可以上下拖动调整两栏高度，也能左右拖动改变宽度。

### 知识库设置

![知识库设置](docs/screenshots/libraries.png)

每个库可以调整「候选词倍率」，也可以直接编辑该库的分类档案（档案全文就是分类提示词）。

> 截图中的标题、作者、来源域名、语雀空间与库标识均为示例数据，不对应任何真实账号或文章。

---

## 快速开始

### 1. 准备环境

- Go 1.27 或更高版本
- 一个语雀账号，以及语雀开放 API 的 Token
- 一个 OpenAI 兼容的大模型接口（分类和释义各用一个模型）

### 2. 取代码与编译

```bash
git clone https://github.com/2205527816/yuque-knowledge-relay.git
cd yuque-knowledge-relay/goapp
go build -o ../knowledge-relay .
```

编译产物是一个单文件可执行程序，运行时不依赖 Go 环境。

### 3. 放配置

在仓库根目录复制 `config.example.yaml` 为 `config.yaml`，复制 `.env.example` 为 `.env`。仓库根目录与下文的 `goapp/` 是上下级目录。

1. 在配置中填写模型地址、分类和释义模型名。把各语雀库的 `namespace` 和 `slug` 换成自己的值。
2. 在本地环境设置 `YUQUE_TOKEN`、`LLM_API_KEY`、`KB_ADMIN_USERNAME` 和 `KB_ADMIN_PASSWORD`。首次启动需要同时设置管理员名和密码。后台保存模型密钥还需配置 `KB_CONFIG_ENCRYPTION_KEY`，详见 [部署文档](docs/DEPLOY.md)。
3. 首次启动前填写目标库。库表为空时才会初始化，重启不会覆盖已有库的位置或倍率。仅在本机 HTTP 调试时可设置 `KB_COOKIE_SECURE=false`，公网 HTTPS 使用 `true`。启动时优先使用已有环境变量。保管好本地配置，避免提交密钥。

### 4. 准备分类档案

默认按六个中类组织十五个正式库，示例配置与 `profiles/` 一一对应。只调整收录边界时可修改对应档案，建议保留二级分类身份，并说明下列内容。

```markdown
## 定位
一句话说明这个库收什么。

## 收录范围
- 3 到 8 条具体主题与体裁。

## 典型主题
关键词或短语，用顿号分隔。

## 边界与排除
- 与相邻库怎么区分，写清「谁归谁」。

## 主次判断与评分
给出 0.80~1.00、0.50~0.79、0.20~0.49、0~0.19 四档的判据。
```

档案文件名与库名必须一致。更名或调整分组还需同步修改 `goapp/classify.go` 中的 `classificationGroups` 和分类提示词并重建程序。待定库单独配置，不参与评分。

### 5. 启动

```bash
cd goapp                    # 模板按相对路径读取，必须在 goapp 目录下启动
../knowledge-relay -addr 127.0.0.1:8010 -root ..
```

打开 `http://127.0.0.1:8010`。首次启动会自动建库建表，并把输入目录、归档目录准备好。公网部署时，Go 应用自己处理浏览器 Basic Auth challenge，并在成功后建立 HttpOnly session 和 CSRF 状态。

### 6. 导入第一篇文章

三种方式任选：

- **放进收件箱**：把 `.md` / `.html` 放进 `inbox/`，点页面上的「扫描收件箱」。
- **网页上传**：页面顶部的「选择文件 → 上传并处理」。
- **简悦 Webhook**：见下一节。

导入后页面会出现批次进度条，处理完成后文章出现在「待审核」。

### 7. 审核并写回

点开一篇文章：

1. 看左边的预览，确认注释词位置是否合适；
2. 在右边取消不需要的词、修改释义，或手动加词；
3. 点「写回语雀」。

首次写回直接提交带注释的成稿。已有文档先回读再更新。点击后，下一篇就绪即切换，队列末尾返回首页。请以队列中的最终状态判断写回结果。远端内容变化或基线无法核实时，先保留远端内容并核对差异。

- 手动添加按正文、原释义、补充释义、手改释义依次定位。段落内只标记同词首次命中，可识别行内代码中的完整英文标识符。
- 「倍增！」在后台补充新词，不阻塞下一篇。改分类和添加词条前会先提交已有编辑。另一个页面已更新同一词条时会提示冲突。
- 标题旁的 Aa 可调字体和字号，支持联动注释栏。偏好保存在当前浏览器，按账号区分。

---

## 接入简悦（SimpRead）

1. 管理员创建账户后，登录 `/account` 生成个人 Webhook token。
2. 打开简悦设置 → 服务 → Webhook，把 `scripts/simpread-webhook.example.json` 的 URL 改成你的 HTTPS 地址，并把 `X-Ingest-Key` 设置为该账户的 token。
3. 在简悦里触发导出，正文会以 HTML 形式 POST 到 `/ingest/simpread`，文章归属到 token 对应的账户。
4. 也可以安装 `scripts/simpread-kb-relay.user.js`。发布版脚本只使用 HTTPS，需在本地填写自己的 endpoint 和 Webhook token。

Go 应用会校验 `X-Ingest-Key`，旧版固定 token 可以通过部署环境变量兼容到明确指定的账户。不要把真实 token 提交到仓库。

---

## 账户、后台与数据隔离

- `KB_ADMIN_USERNAME` 和 `KB_ADMIN_PASSWORD` 只用于首次初始化管理员账户。
- `KB_CONFIG_ENCRYPTION_KEY` 用于加密后台保存的模型 API Key，只放在部署环境。
- `/admin/settings` 管理 Provider、Base URL、模型、API Key、抽词提示词和释义提示词。
- `/admin/users` 管理普通用户。管理员页面使用独立模板，不改变文章队列的入口和视觉。
- 文章、批次、词条、草稿和队列进度按账户 owner 隔离。

## 配置项说明

| 配置 | 作用 | 默认 |
|---|---|---|
| `yuque.token` | 语雀开放 API Token | 空 |
| `yuque.pending_library` | 待定库名称，无法分类时落到这里 | `SimpRead待定` |
| `llm.classify_model` | 分类用的模型 | 必填 |
| `llm.explain_model` | 释义用的模型 | 必填 |
| `limits.density` | 每千字推荐几个注释词 | `2.5` |
| `limits.floor` / `hard_cap` | 推荐数量下限 / 上限 | `3` / `14` |
| `classify.threshold` | 中类置信度阈值 | `0.5` |
| `classify.body_chars` | 分类正文节选预算，按首、中、尾取样 | `3000` |
| `explain.online` | 启用词典与专业来源直查 | 示例为 `true` |
| `explain.proxy` | 联网查询走的代理，留空为直连 | 空 |
| `retention.auto_archive_written` | 写回成功后自动归档本地记录 | `false` |

注释词数量公式：`clamp(ceil(字数U / 1000 × density × 库倍率), floor, hard_cap)`。库倍率可以在网页上按库单独调。

---

## 安全须知

- 公网部署时必须配置管理员账户、HTTPS、`KB_CONFIG_ENCRYPTION_KEY` 和安全 Cookie。应用会在 Go 层处理 Basic Auth、session、CSRF 和 Webhook token。
- 所有密钥只从 `config.yaml` 或 `.env` 读取，**不要提交到仓库**。仓库自带的 `.gitignore` 已排除 `.env`、`config.yaml`、数据库和日志。
- 写回会整篇替换语雀文档正文。远端被改过时程序会停下来，请先看清提示再决定是否强制覆盖。

---

## 文档目录

| 文档 | 内容 |
|---|---|
| [`docs/PHASE-20261128.md`](docs/PHASE-20261128.md) | 账户、隔离、后台和前端修复回顾 |
| [docs/PIPELINE.md](docs/PIPELINE.md) | 全流程、状态机、批次与写回队列、冲突处理 |
| [docs/API.md](docs/API.md) | 所有 HTTP 接口与命令行参数 |
| [docs/DESIGN.md](docs/DESIGN.md) | 技术实现：数据表、分类、抽词、释义、排版规则 |
| [docs/DEPLOY.md](docs/DEPLOY.md) | systemd + Nginx 部署示例（含认证配置） |
| [docs/FAQ.md](docs/FAQ.md) | 常见问题与排错 |

## 目录结构

```
goapp/                     Go 源码（单一 main 包）
  main.go                  入口、路由注册、页面数据
  config.go                配置加载与环境变量覆盖
  db.go                    表结构与增量补列
  ingest.go                解析、标题与链接归一化、正文哈希
  classify.go              库档案加载、打分提示词、分数校验
  terms.go                 候选词抽取、可注性过滤与排序
  explain.go               释义生成，与 direct.go 配合直查来源
  render.go                排版硬规则渲染
  pipeline.go              建档与写回
  pipeline_ai.go           导入、分类、抽词、重试、超时收口
  writequeue.go            写回队列（跨重启）
  routes_post.go           批量、上传、扫描、进度
  templates/               页面模板
  testdata/                测试样例
app/static/                静态资源（样式、图标、印章、字体）
profiles/                  每个库一份分类档案
scripts/                   简悦 Webhook 与用户脚本模板
docs/                      设计与部署文档
```

## 许可证

MIT，见 [LICENSE](LICENSE)。第三方资源（Noto Sans SC 字体、Go 依赖）的授权见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
