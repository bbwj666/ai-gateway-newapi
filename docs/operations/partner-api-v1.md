# Partner API v1 接口文档

## 1. 概览

Partner API v1 面向内部可信系统提供服务端到服务端调用能力，不依赖浏览器登录态，不使用前端 Cookie 或 Session。

典型使用场景：

- 内部系统创建普通用户。
- 内部系统为指定用户创建 API Key。
- 内部系统为用户增加额度，并通过外部请求号保证幂等。
- 内部系统查询使用日志、日志统计、模型价格和管理概览。
- 内部系统启用或禁用用户、启用或禁用 Key、软删除 Key。

Partner API v1 的所有用户级操作都限制在 `PARTNER_API_DEFAULT_GROUP` 指定的分组内。示例：

```bash
PARTNER_API_DEFAULT_GROUP=partner-default
```

## 2. 部署配置

必须配置以下环境变量：

| 环境变量 | 必填 | 说明 |
|---|---|---|
| `PARTNER_API_ENABLED` | 是 | 设置为 `true` 后启用 `/api/partner/*`。 |
| `PARTNER_API_TOKEN` | 是 | Partner API 服务 Token，用于 Bearer 鉴权。不要写入日志、文档、提交信息或响应。 |
| `PARTNER_API_ALLOWED_IPS` | 是 | 调用方 IP 白名单，支持单个 IP 和 CIDR，多个值可用逗号、空格或换行分隔。 |
| `PARTNER_API_DEFAULT_GROUP` | 是 | Partner API 固定操作的用户分组。 |

通用部署示例：

```bash
PARTNER_API_ENABLED=true
PARTNER_API_TOKEN=<secret value>
PARTNER_API_ALLOWED_IPS=127.0.0.1,::1,172.18.0.0/16
PARTNER_API_DEFAULT_GROUP=partner-default
```

部署注意事项：

- `PARTNER_API_TOKEN` 是敏感信息，文档中只能使用 `<secret value>` 占位。
- Docker 部署下，如果从宿主机通过映射端口访问容器，应用看到的来源 IP 可能是 Docker bridge 地址，例如 `172.18.0.1`，因此需要把 Docker bridge CIDR 加入 `PARTNER_API_ALLOWED_IPS`。
- 如果使用自定义默认分组，需要在 New API 后台同步配置该分组的分组倍率、模型价格和渠道。否则用户会被创建到指定分组，但模型价格列表可能为空，LLM 调用也可能没有可用渠道。

## 3. 调试前准备

### 3.1 curl 环境变量

在本机调试时，通过环境变量传入服务地址和 Partner Token：

```bash
export BASE="http://127.0.0.1:3000"
export PARTNER_API_TOKEN="<secret value>"
```

访问远程部署时：

```bash
export BASE="http://example.com:3000"; export PARTNER_API_TOKEN="replace-with-partner-token"
```

### 3.2 Python 公共请求方法

下面每个 Python 示例都复用这个公共方法：

```python
import json
import os
import urllib.request
import urllib.error

BASE = os.environ.get("BASE", "http://example.com:3000")
PARTNER_API_TOKEN = os.environ["PARTNER_API_TOKEN"]

def partner_request(method, path, body=None):
    data = json.dumps(body).encode("utf-8") if body is not None else None
    headers = {"Authorization": f"Bearer {PARTNER_API_TOKEN}"}
    if body is not None:
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(BASE + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            return resp.status, json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8")
        return exc.code, json.loads(raw) if raw else None
```

## 4. 鉴权与访问控制

每个 Partner API 请求都必须携带：

```http
Authorization: Bearer $PARTNER_API_TOKEN
```

请求会在以下情况下被拒绝：

- `PARTNER_API_ENABLED` 未设置为 `true`。
- 缺少 `Authorization` 请求头。
- Bearer Token 错误。
- 调用方 IP 不在 `PARTNER_API_ALLOWED_IPS` 中。

安全约束：

- API 不会返回 `PARTNER_API_TOKEN`。
- 创建用户时 `password` 必传，但密码不会在响应中返回。
- 创建 Key 时会返回 Key 明文，但只返回一次。
- Key 列表、搜索、详情接口只返回 masked key。

## 5. 统一响应格式

成功响应：

```json
{ "success": true, "message": "", "data": {} }
```

业务错误响应：

```json
{ "success": false, "message": "error message" }
```

特殊状态码：

- 充值幂等冲突返回 HTTP `409`。
- 其他业务错误通常保持 New API 风格，响应体中 `success=false`。

## 6. 接口参考

### 6.1 创建用户

`POST /api/partner/users`

请求体：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `username` | string | 是 | 用户名，不能重复。 |
| `password` | string | 是 | 用户密码，必传。服务端会加密保存，不会在响应中返回。 |
| `display_name` | string | 否 | 展示名称，用于后台展示和人工识别；不参与唯一性判断。未传时默认等于 `username`。 |
| `initial_quota` | integer | 否 | 初始额度，不传默认为 0，不能小于 0。 |
| `role` | integer | 否 | 不允许创建管理员或 root。传入管理员角色会被拒绝。 |
| `remark` | string | 否 | 审计备注。 |

行为说明：

- 用户始终创建为普通用户。
- 用户默认启用。
- `username` 是唯一登录/识别字段；`display_name` 只是展示名称，可以和 `username` 不同。
- 用户固定进入 `PARTNER_API_DEFAULT_GROUP`，当前 110 为 `mPlatform`。
- `password` 必传，服务端加密保存，响应中不返回。
- 创建成功后返回 `id`，后续用户级操作都使用这个 user id。
- 不提供用户硬删除接口。

curl 示例：

```bash
curl -sS "$BASE/api/partner/users" -H "Authorization: Bearer $PARTNER_API_TOKEN" -H "Content-Type: application/json" -d "{\"username\":\"partner_demo_001\",\"password\":\"DemoPass123\",\"display_name\":\"Partner Demo\",\"initial_quota\":0,\"remark\":\"manual test\"}"
```

Python 示例：

```python
status, resp = partner_request("POST", "/api/partner/users", {
    "username": "partner_demo_001",
    "password": "DemoPass123",
    "display_name": "Partner Demo",
    "initial_quota": 0,
    "remark": "manual test",
})
print(status, resp)
user_id = resp["data"]["id"]
```

### 6.2 用户列表

`GET /api/partner/users`

查询参数：

| 参数 | 说明 |
|---|---|
| `p` | 页码，从 0 开始。 |
| `page_size` | 每页数量。 |

curl 示例：

```bash
curl -sS "$BASE/api/partner/users?p=0&page_size=10" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
status, resp = partner_request("GET", "/api/partner/users?p=0&page_size=10")
print(status, resp)
```

### 6.3 搜索用户

`GET /api/partner/users/search`

查询参数：

| 参数 | 说明 |
|---|---|
| `keyword` | 搜索关键字。 |
| `p` | 页码，从 0 开始。 |
| `page_size` | 每页数量。 |

curl 示例：

```bash
curl -sS "$BASE/api/partner/users/search?keyword=partner_demo_001&p=0&page_size=10" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
status, resp = partner_request("GET", "/api/partner/users/search?keyword=partner_demo_001&p=0&page_size=10")
print(status, resp)
```

### 6.4 用户详情

`GET /api/partner/users/:id`

路径参数：

| 参数 | 说明 |
|---|---|
| `id` | 用户 ID。创建用户接口会返回该字段。 |

curl 示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
user_id = os.environ["USER_ID"]
status, resp = partner_request("GET", f"/api/partner/users/{user_id}")
print(status, resp)
```

### 6.5 启用或禁用用户

`POST /api/partner/users/:id/manage`

路径参数：

| 参数 | 说明 |
|---|---|
| `id` | 用户 ID。 |

请求体：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `action` | string | 是 | `enable` 或 `disable`。 |
| `remark` | string | 否 | 审计备注。 |

curl 禁用示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/manage" -H "Authorization: Bearer $PARTNER_API_TOKEN" -H "Content-Type: application/json" -d '{"action":"disable","remark":"manual disable user"}'
```

curl 启用示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/manage" -H "Authorization: Bearer $PARTNER_API_TOKEN" -H "Content-Type: application/json" -d '{"action":"enable","remark":"manual enable user"}'
```

Python 示例：

```python
user_id = os.environ["USER_ID"]
status, resp = partner_request("POST", f"/api/partner/users/{user_id}/manage", {
    "action": "disable",
    "remark": "manual disable user",
})
print(status, resp)
```

### 6.6 创建 Key

`POST /api/partner/users/:id/tokens`

路径参数：

| 参数 | 说明 |
|---|---|
| `id` | 用户 ID。 |

请求体：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `name` | string | 否 | Key 名称。不传时自动生成 `partner-<timestamp>-<random>`。 |
| `remark` | string | 否 | 审计备注。 |

行为说明：

- 创建成功后返回 `user_id`、`username`、`name`、`key`。
- `key` 是明文 Key，只返回这一次。
- Key 不限制模型。
- Key 不单独限额，消费扣用户额度。

curl 示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/tokens" -H "Authorization: Bearer $PARTNER_API_TOKEN" -H "Content-Type: application/json" -d '{"name":"partner-demo-key","remark":"manual create key"}'
```

Python 示例：

```python
user_id = os.environ["USER_ID"]
status, resp = partner_request("POST", f"/api/partner/users/{user_id}/tokens", {
    "name": "partner-demo-key",
    "remark": "manual create key",
})
print(status, resp)
user_key = resp["data"]["key"]
```

### 6.7 Key 列表

`GET /api/partner/users/:id/tokens`

查询参数：

| 参数 | 说明 |
|---|---|
| `p` | 页码，从 0 开始。 |
| `page_size` | 每页数量。 |

返回说明：

- `key` 只返回 masked key，不返回明文 Key。

curl 示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/tokens?p=0&page_size=10" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
user_id = os.environ["USER_ID"]
status, resp = partner_request("GET", f"/api/partner/users/{user_id}/tokens?p=0&page_size=10")
print(status, resp)
token_id = resp["data"]["items"][0]["id"]
```

### 6.8 搜索 Key

`GET /api/partner/users/:id/tokens/search`

查询参数：

| 参数 | 说明 |
|---|---|
| `keyword` | 按 Key 名称搜索。 |
| `p` | 页码，从 0 开始。 |
| `page_size` | 每页数量。 |

curl 示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/tokens/search?keyword=partner-demo-key&p=0&page_size=10" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
user_id = os.environ["USER_ID"]
status, resp = partner_request("GET", f"/api/partner/users/{user_id}/tokens/search?keyword=partner-demo-key&p=0&page_size=10")
print(status, resp)
```

### 6.9 Key 详情

`GET /api/partner/users/:id/tokens/:token_id`

路径参数：

| 参数 | 说明 |
|---|---|
| `id` | 用户 ID。 |
| `token_id` | Key ID。 |

返回说明：

- `key` 只返回 masked key，不返回明文 Key。

curl 示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/tokens/$TOKEN_ID" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
user_id = os.environ["USER_ID"]
token_id = os.environ["TOKEN_ID"]
status, resp = partner_request("GET", f"/api/partner/users/{user_id}/tokens/{token_id}")
print(status, resp)
```

### 6.10 启用或禁用 Key

`PUT /api/partner/users/:id/tokens/:token_id/status`

请求体：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `action` | string | 是 | `enable` 或 `disable`。 |
| `remark` | string | 否 | 审计备注。 |

curl 禁用示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/tokens/$TOKEN_ID/status" -X PUT -H "Authorization: Bearer $PARTNER_API_TOKEN" -H "Content-Type: application/json" -d '{"action":"disable","remark":"manual disable key"}'
```

curl 启用示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/tokens/$TOKEN_ID/status" -X PUT -H "Authorization: Bearer $PARTNER_API_TOKEN" -H "Content-Type: application/json" -d '{"action":"enable","remark":"manual enable key"}'
```

Python 示例：

```python
user_id = os.environ["USER_ID"]
token_id = os.environ["TOKEN_ID"]
status, resp = partner_request("PUT", f"/api/partner/users/{user_id}/tokens/{token_id}/status", {
    "action": "disable",
    "remark": "manual disable key",
})
print(status, resp)
```

### 6.11 删除 Key

`DELETE /api/partner/users/:id/tokens/:token_id`

说明：

- 删除为软删除。
- 删除后 Key 不能继续调用模型。

curl 示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/tokens/$TOKEN_ID" -X DELETE -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
user_id = os.environ["USER_ID"]
token_id = os.environ["TOKEN_ID"]
status, resp = partner_request("DELETE", f"/api/partner/users/{user_id}/tokens/{token_id}")
print(status, resp)
```

### 6.12 充值

`POST /api/partner/users/:id/quota/topup`

请求体：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `amount` | integer | 是 | 增加额度，必须大于 0。 |
| `external_request_id` | string | 是 | 外部请求号，用于幂等控制。 |
| `remark` | string | 否 | 充值备注和审计备注。 |

幂等规则：

- 相同 `external_request_id` 且参数一致：返回第一次结果，不重复加额度。
- 相同 `external_request_id` 但参数不一致：返回 HTTP `409`。
- 充值只增加额度，不做扣减。

curl 示例：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/quota/topup" -H "Authorization: Bearer $PARTNER_API_TOKEN" -H "Content-Type: application/json" -d '{"amount":1000000,"external_request_id":"manual-test-001","remark":"manual topup"}'
```

Python 示例：

```python
user_id = os.environ["USER_ID"]
status, resp = partner_request("POST", f"/api/partner/users/{user_id}/quota/topup", {
    "amount": 1000000,
    "external_request_id": "manual-test-001",
    "remark": "manual topup",
})
print(status, resp)
```

curl 重复充值幂等验证：

```bash
curl -sS "$BASE/api/partner/users/$USER_ID/quota/topup" -H "Authorization: Bearer $PARTNER_API_TOKEN" -H "Content-Type: application/json" -d '{"amount":1000000,"external_request_id":"manual-test-001","remark":"manual topup"}'
```

curl 重复单号不同金额冲突验证：

```bash
curl -i -sS "$BASE/api/partner/users/$USER_ID/quota/topup" -H "Authorization: Bearer $PARTNER_API_TOKEN" -H "Content-Type: application/json" -d '{"amount":1000001,"external_request_id":"manual-test-001","remark":"conflict test"}'
```

### 6.13 使用 Key 调用 LLM

`POST /v1/chat/completions`

说明：

- 这是 New API 的模型调用接口，不属于 `/api/partner/*`。
- 使用创建 Key 返回的明文 `key` 作为 Bearer Token。
- 默认分组为 `mPlatform` 时，模型需要在 `mPlatform` 下有可用渠道。

curl 示例：

```bash
curl -sS "$BASE/v1/chat/completions" -H "Authorization: Bearer $USER_KEY" -H "Content-Type: application/json" -d '{"model":"gpt-5.4","messages":[{"role":"user","content":"Say OK only."}],"max_tokens":5}'
```

Python 示例：

```python
USER_KEY = os.environ["USER_KEY"]

def llm_request(body):
    data = json.dumps(body).encode("utf-8")
    req = urllib.request.Request(
        BASE + "/v1/chat/completions",
        data=data,
        headers={"Authorization": f"Bearer {USER_KEY}", "Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=120) as resp:
        return resp.status, json.loads(resp.read().decode("utf-8"))

status, resp = llm_request({
    "model": "gpt-5.4",
    "messages": [{"role": "user", "content": "Say OK only."}],
    "max_tokens": 5,
})
print(status, resp)
```

### 6.14 使用日志

`GET /api/partner/logs`

查询参数：

| 参数 | 说明 |
|---|---|
| `type` | 日志类型。 |
| `start_timestamp` | 开始时间戳。 |
| `end_timestamp` | 结束时间戳。 |
| `username` | 按用户名过滤。 |
| `token_name` | 按 Key 名称过滤。 |
| `model_name` | 按模型名称过滤。 |
| `channel` | 按渠道 ID 过滤。 |
| `group` | 兼容参数。实际查询会强制使用 `PARTNER_API_DEFAULT_GROUP`。 |
| `request_id` | 按 New API 请求 ID 过滤。 |
| `upstream_request_id` | 按上游请求 ID 过滤。 |
| `p` | 页码，从 0 开始。 |
| `page_size` | 每页数量。 |

curl 示例：

```bash
curl -sS "$BASE/api/partner/logs?username=partner_demo_001&p=0&page_size=20" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
status, resp = partner_request("GET", "/api/partner/logs?username=partner_demo_001&p=0&page_size=20")
print(status, resp)
```

### 6.15 日志统计

`GET /api/partner/logs/stat`

查询参数与 `/api/partner/logs` 保持一致，统计语义参照 New API `/api/log/stat`。

curl 示例：

```bash
curl -sS "$BASE/api/partner/logs/stat?username=partner_demo_001" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
status, resp = partner_request("GET", "/api/partner/logs/stat?username=partner_demo_001")
print(status, resp)
```

### 6.16 模型价格

`GET /api/partner/models`

返回说明：

| 字段 | 说明 |
|---|---|
| `group` | 当前 Partner API 默认分组。 |
| `items` | 模型价格列表。 |
| `availability_scope` | 固定为 `configured`。 |
| `model_ratio` | 应用分组倍率后的模型倍率。 |
| `model_price` | 应用分组倍率后的模型价格。 |
| `group_ratio` | 当前分组倍率。 |

说明：

- 接口不做渠道健康检查。
- 如果默认分组是 `mPlatform`，模型需要开放给 `mPlatform` 并配置对应渠道；否则接口仍返回 `success=true`，但 `items` 为空。

curl 示例：

```bash
curl -sS "$BASE/api/partner/models" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
status, resp = partner_request("GET", "/api/partner/models")
print(status, resp)
```

### 6.17 管理概览

`GET /api/partner/overview`

返回字段：

| 字段 | 说明 |
|---|---|
| `users_total` | 默认分组下用户总数。 |
| `users_enabled` | 默认分组下启用用户数。 |
| `tokens_total` | 默认分组下 Key 总数。 |
| `tokens_enabled` | 默认分组下启用 Key 数。 |
| `quota_total` | 默认分组下用户剩余额度合计。 |
| `used_quota_total` | 默认分组下历史已用额度合计。 |
| `today_requests` | 今日请求数。 |
| `today_quota` | 今日额度消耗。 |
| `today_prompt_tokens` | 今日 prompt tokens。 |
| `today_completion_tokens` | 今日 completion tokens。 |
| `today_errors` | 今日错误数。 |

curl 示例：

```bash
curl -sS "$BASE/api/partner/overview" -H "Authorization: Bearer $PARTNER_API_TOKEN"
```

Python 示例：

```python
status, resp = partner_request("GET", "/api/partner/overview")
print(status, resp)
```

## 7. 验收流程

建议按以下顺序验收：

1. 配置环境变量并启动 new-api。
2. 调用创建用户接口，确认用户进入 `mPlatform`，并记录返回的 `id` 为 `USER_ID`。
3. 使用 `USER_ID` 调用创建 Key 接口，确认明文 Key 只在创建响应中出现。
4. 使用 `USER_ID` 调用 Key 列表接口，确认只返回 masked key。
5. 使用 `USER_ID` 调用充值接口。
6. 使用相同 `external_request_id` 重复充值，确认不会重复加额度。
7. 使用相同 `external_request_id` 但不同金额充值，确认返回 HTTP `409`。
8. 使用创建的 Key 调用一次 LLM。
9. 查询使用日志。
10. 查询日志统计。
11. 查询模型价格。
12. 查询管理概览。
13. 禁用用户后再次调用 LLM，确认失败。
14. 启用用户后再次调用 LLM，确认恢复。
15. 禁用 Key 后再次调用 LLM，确认失败。

## 8. 审计日志

以下操作会记录 Partner API 审计信息：

- 创建用户。
- 创建 Key。
- 充值。
- 启用或禁用用户。
- 启用或禁用 Key。
- 删除 Key。

审计信息包含：

- `action`
- `target`
- `caller_ip`
- `request_id`
- `remark`

## 9. 安全注意事项

- `PARTNER_API_TOKEN` 只能存放在密钥管理或安全环境变量中。
- 不要在日志、响应、提交信息、Issue 评论或文档中暴露真实 Token。
- 创建 Key 接口返回的 Key 明文只展示一次，调用方必须自行安全保存。
- `PARTNER_API_ALLOWED_IPS` 应限制为内部调用方网络。
- 如果创建 Key 的响应可能泄露，应立即禁用或删除该 Key，并重新创建。
- v1 不提供用户硬删除、多 Partner 凭证和按 scope 划分的 Partner 凭证。
