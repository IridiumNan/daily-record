# 每日记录（daily-record）

一个面向个人的轻量级每日指标记录应用：Go 标准库实现、服务端渲染、追加写 CSV、单二进制部署。适合阶段性实验或习惯追踪，例如记录「午休时长」与「下午精力」的关系。

## 功能

- **新建表单**：填写标题，动态添加任意字段（`评分 1-10` 圆形单选 / `文本框`）。
- **今日待办队列**：按创建顺序逐个填写；有下一个表单时按钮为「保存并进入下一个表单」，最后一个为「提交」。
- **重复访问保护**：某个表单今天已提交后，再次访问会显示「今日已填写」，可跳转到下一个未填表单，或进入修改模式。
- **表单管理**：进行中 / 已归档分组展示，一键归档、取消归档；每个表单都能下载 CSV；支持打包下载全部 CSV。
- **完成页**：今日全部提交后展示，附创建表单、查看/导出数据、修改今日记录的入口。
- **表单片段缓存**：服务启动与新建表单时，将字段控件预渲染为静态 HTML 片段并缓存在内存中。
- **无外部依赖**：只使用 Go 标准库，`go build` 得到单个二进制文件。

## 快速开始

需要 Go 1.22+（开发时使用 Go 1.26）。

```bash
go run .                      # 打开 http://127.0.0.1:8080
# 或者
go build -o daily-record .
./daily-record -addr 127.0.0.1:8080 -data data
```

参数：

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-addr` | `127.0.0.1:8080` | HTTP 监听地址。默认只监听本机回环地址。 |
| `-data` | `data` | 数据目录（相对路径基于当前工作目录）。 |

> 应用没有登录鉴权，默认只绑定 `127.0.0.1`。若改为 `0.0.0.0:8080` 在内网共享，请自行确认网络边界。浏览器跨站表单提交会因 `Origin` 校验被拒绝，但 DNS rebinding、本地恶意程序和能直连端口的客户端仍不受保护；敏感场景请放到带认证的反向代理之后。

## 使用流程

1. 打开首页，创建第一个表单（例如「午休与下午状态追踪」，加一个评分字段和一个文本字段）。
2. 首页会自动进入 `/todo/0`，逐项填写并提交。
3. 全部填完后进入 `/todo/done`；之后可在「表单管理」里查看、下载或归档表单。
4. 想修改今天的记录时，从完成页或「今日已填写」页进入修改模式，重新提交会追加一条新记录。

## 数据格式

```text
data/
├── forms.json          # 表单元数据（进行中 + 已归档）
└── csv/
    └── <form_id>.csv   # 每个表单一个追加写的记录文件
```

`forms.json` 示例：

```json
[
  {
    "id": "nap_study_202612",
    "title": "午休与下午状态追踪",
    "status": "active",
    "order": 0,
    "created_at": "2026-12-06T17:00:00+08:00",
    "fields": [
      { "key": "field_1", "label": "午休时长（分钟）", "type": "text" },
      { "key": "field_2", "label": "下午整体精力", "type": "rating" }
    ]
  }
]
```

CSV 首两列为日期与精确时间戳，随后是各字段：

```csv
date,timestamp,field_1,field_2
2026-12-06,2026-12-06 18:10:05,30,8
2026-12-06,2026-12-06 21:05:12,35,7
```

- 每次提交都**追加**新行，不覆盖历史；同一天多次提交会有多行。
- 用 `date` + `timestamp` 可以还原当天最新值。例如 Pandas：

```python
import pandas as pd

df = pd.read_csv("data/csv/nap_study_202612.csv", parse_dates=["date"])
latest = (
    df.sort_values("timestamp")
      .drop_duplicates(subset=["date"], keep="last")
      .reset_index(drop=True)
)
```

- 字段 `key` 由系统自动生成（`field_1`、`field_2`…），`forms.json` 中是 key 与显示名称的对应关系。
- 文本字段可能包含逗号、换行；CSV 由 Go 的 `encoding/csv` 负责引号转义。
- 新建的数据目录权限为 `0700`，数据文件为 `0600`，默认仅运行服务的系统用户可读。

## 时区

「今天」按**服务端本地时区**（`time.Local`）的 `2006-01-02` 判断；CSV 的 `timestamp` 不含时区偏移。跨时区部署时请通过 `TZ` 环境变量固定时区，例如：

```bash
TZ=Asia/Shanghai ./daily-record
```

## 开发与测试

```bash
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
```

测试覆盖存储层（创建、追加、归档、重载恢复、ZIP 导出、路径校验）以及主要 HTTP 流程（待办流转、重复访问、修改模式、空队列、越界重定向、表单新建与归档、CSV/ZIP 下载、静态资源、404/405、跨日切换）。

## 目录结构

```text
.
├── main.go                     # 启动、参数、优雅退出
├── internal/
│   ├── store/
│   │   ├── store.go            # forms.json + CSV 存储、并发控制、ZIP
│   │   └── store_test.go
│   └── web/
│       ├── server.go           # 路由、中间件、静态资源
│       ├── handlers.go         # 各页面与表单处理
│       ├── render.go           # 页面数据模型与渲染
│       ├── templates.go        # 模板加载、片段渲染与缓存
│       ├── templates/          # SSR 模板
│       ├── static/             # style.css / app.js / favicon.svg
│       └── web_test.go
├── data/                       # 运行时数据（默认，不提交版本库）
├── problems.md                 # 实现中的决策与已知问题
└── README.md
```

## 设计说明

更细的取舍、边界处理与已知限制见 [problems.md](problems.md)。
