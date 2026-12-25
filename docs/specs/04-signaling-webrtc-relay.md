# Spec 04：信令协议、WebRTC 穿透与 `vmic-relay` 后端规格

## 1. 四种连接路径与加密策略
1. **局域网自动（mDNS + 自签名 `wss://`）**：
   - 接收端广播 `_vmic._tcp.local.`（TXT 字段：`ver=1`, `name=<device_name>`, `port=<wss_port>`），过滤 loopback / link-local / Docker / VPN 虚拟网卡。
   - 局域网 WebRTC 禁用 mDNS Host 混淆，直接交换内网 IP Host Candidate。
   - 握手端口使用运行时自签 TLS 证书（`wss://`），并将本地 SDP DTLS Fingerprint 参与 `pin_hmac` 计算以防中间人篡改。
2. **局域网/专线手动**：手动输入 `IP:Port` + PIN，复用上述自签名 `wss://` 握手。
3. **公网自动（`vmic-relay`）**：两端连入同一个中继地址，按房间号 + PIN 握手；WebRTC 优先 STUN 打洞，失败自动走内置 TURN 中继（DTLS-SRTP 端到端加密，中继无法解密音频）。
4. **无服务器离线兜底（Full SDP 连接码）**：
   - 无法使用 Trickle ICE：发射端与接收端在导出前均须等待 `webrtc.GatheringCompletePromise(pc)`（配合 `4s` 超时）收集完整 ICE Candidate。
   - 剔除无关视频/多余编解码行后，将 `{sdp, device_name}` 做 `JSON → gzip → Base64URL` 生成紧凑连接码。
   - UI 明确标注：仅适用于局域网或非对称型 NAT，双端严格对称 NAT 请使用 `vmic-relay`。

---

## 2. 统一两步挑战-响应信令协议（`internal/transport/signaling/protocol.go`）

LAN 接收端与 `vmic-relay` 共用同一协议：

### 2.1 消息定义
```go
type Envelope struct {
    Type string          `json:"type"`
    Data json.RawMessage `json:"data,omitempty"`
}
```

| `type` | 方向 | 关键字段 | 说明 |
| :--- | :--- | :--- | :--- |
| `hello` | Client → Server | `room`, `role`, `client_instance_id`, `device_name`, `token` | 发起握手，宣告角色与实例 ID |
| `challenge` | Server → Client | `nonce` (32-byte hex), `expires_in` (30) | 单连接一次性随机挑战值 |
| `join` | Client → Server | `room`, `role`, `pin_hmac`, `dtls_fp` | `pin_hmac = HMAC-SHA256(key=pin, msg=room+"|"+role+"|"+nonce+"|"+dtls_fp)` |
| `joined` | Server → Client | `epoch`, `ice_servers` (含 1h 动态 TURN 凭证) | 鉴权通过，分配当前 `session_epoch` |
| `error` | Server → Client | `code`, `message` | 标准错误码：`auth_failed`, `rate_limited`, `challenge_expired`, `room_not_found`, `takeover_busy`, `takeover_rejected`, `takeover_timeout` |
| `takeover_request` | Server → Receiver | `request_id`, `epoch`, `new_sender_name`, `source` | 通知接收端弹窗确认（15s 倒计时） |
| `takeover_decision` | Receiver → Server | `request_id`, `epoch`, `approved`, `reason` | 接收端用户点击允许/拒绝 |
| `offer` / `answer` | Bidirectional | `epoch`, `sdp` | WebRTC SDP 交换 |
| `ice_candidate` | Bidirectional | `epoch`, `candidate` | Trickle ICE 候选 |
| `state` | Bidirectional | `epoch`, `muted`, `rnnoise`, `vad` | 状态同步（建连后优先走 DataChannel） |
| `kicked` | Server → OldSender | `epoch`, `reason` | 被新发射端合法接管，收到后停止自动重连 |

---

## 3. 权威抢占与防死循环状态机（`internal/session/`）

### 3.1 单一权威与 `session_epoch`
- 公网模式下由 `vmic-relay` 房间协程作为唯一权威；LAN 模式下由接收端作为唯一权威。
- 每次新会话建立或抢占批准，权威端将 `session_epoch` 原子加 1；任何携带旧 `epoch` 的控制/SDP/ICE 消息一律丢弃。

### 3.2 状态转移表
| 当前状态 | 事件 | 动作 | 下一状态 |
| :--- | :--- | :--- | :--- |
| `Idle` | 合法发射端 `A` 通过 `join` | `epoch++`，下发 `joined`，开始 SDP 握手 | `Connected(A, epoch)` |
| `Connected(A)` | 发射端 `B` 通过 PIN 校验（且 `B` 不在 `revoked`） | 生成 `request_id`，向接收端发 `takeover_request` 并启动 15s 计时 | `PendingTakeover(A, B, reqID)` |
| `PendingTakeover(A, B)` | 第三个发射端 `C` 请求加入 | 立即回复 `C`：`takeover_busy`（`retry_after_sec: 5`） | `PendingTakeover(A, B, reqID)` |
| `PendingTakeover(A, B)` | 接收端回复 `approved=true` | 将 `A.client_instance_id` 加入 **60s `revoked` 集合**；向 `A` 发 `kicked`；关闭 `A` 连接；`epoch++` 放行 `B` | `Connected(B, epoch)` |
| `PendingTakeover(A, B)` | 接收端 `approved=false` 或 15s 超时 | 向 `B` 回复 `takeover_rejected` / `takeover_timeout` | `Connected(A)` |
| `PendingTakeover(A, B)` | 等待期间 `A` 断线 | 取消弹窗，直接 `epoch++` 放行 `B` | `Connected(B, epoch)` |
| 任意 | 处于 `revoked` 集合中的旧端尝试重连 | 权威端在 `hello`/`join` 阶段直接返回 `kicked`，阻止死循环抢占 | 状态不变 |

- **挑战端兜底超时**：`B` 发出 `join` 等待抢占结果时，本地独立启动 `18s`（`15s + 3s` 缓冲）超时计时器，若接收端断网未回包则自动退出等待并提示超时。

### 3.3 断线自动重连
- 仅在 `Connected` 后因网络波动断开（非主动断开、非收到 `kicked`）时触发。
- 指数退避：`1s → 2s → 4s → 8s → 15s`（带 ±20% 随机抖动），上限 15s，重连后自动恢复上次的静音/降噪状态。

---

## 4. 自部署一体化后端（`cmd/vmic-relay`）

### 4.1 启动参数
```sh
vmic-relay \
  --listen :8443 \
  --tls-cert /path/cert.pem --tls-key /path/key.pem \  # 可选，不传则配合反代 wss://
  --turn-port 3478 \
  --public-ip 1.2.3.4 \
  --relay-port-min 49152 --relay-port-max 49252 \
  --secret "your-strong-secret"
```

### 4.2 内置 `pion/turn` 动态凭证
- 遵循标准 TURN REST 短期凭证机制：`username = "<unix_ts_plus_3600>:<room>"`，`password = Base64(HMAC-SHA1(secret, username))`。
- 仅在 `join` 鉴权成功后通过 `joined.ice_servers` 下发，不在客户端落盘。

### 4.3 安全限流与部署产物
- 按源 IP 限制信令连接速率；单房间 PIN 连续错误 5 次锁定 60 秒返回 `rate_limited`。
- 空房间超过 5 分钟自动回收。
- 提供 `deploy/vmic-relay/Dockerfile`（`golang:1.27` 多阶段构建至 `distroless/static` 或 `scratch`，`CGO_ENABLED=0`）与 `docker-compose.yml`（注明开放 TCP 8443、UDP 3478 及 UDP 49152–49252）。

---

## 5. 验收标准
1. 单元测试覆盖：两步 `challenge-response` 正确/错误/过期、抢占并发（A+B+C）、`revoked` 60s 阻止旧端重连、挑战端 18s 超时、离线 Full SDP 编解码与回环建连。
2. 集成测试：本地起 `vmic-relay` 内存实例，两个 `pion/webrtc` Peer 完成 Opus 音频帧收发并验证统计数据（RTT / 丢包 / 码率）非零正常。
