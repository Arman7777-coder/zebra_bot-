# Taxi AI WebSocket Client Guide (Mobile)

Last updated: 2026-03-03

This document explains how a mobile client should connect to the Taxi AI backend via WebSocket, send messages, and authenticate using HMAC. It matches the current backend implementation.

## 1) WebSocket URLs
- `ws://<HOST>/ws`
- `ws://<HOST>/api/ws`

Use **wss://** in production.

## 2) User identity (phone)
The server identifies the user by phone number. You must send the phone either as:
- Query param: `phone=+374...` (recommended for WebSocket)
- Or `X-User-Phone` header (not available in browser WebSocket APIs)

If HMAC is enabled, the `phone` value **must match** what is signed.

## 3) HMAC Authentication (max security)

### 3.1 Required configuration (server)
- `AUTH_HMAC_SECRET` must be set
- `AUTH_HMAC_WINDOW` optional (default 5m)

**Important:** As of now, `/ws` and `/api/ws` are exempt from HMAC in the backend. To enforce HMAC on WebSocket, remove `/ws` and `/api/ws` from the auth-exempt list in `internal/handlers/auth.go`.

### 3.2 Signing payload (exact format)
```
<phone>\n<METHOD>\n<PATH>\n<timestamp>\n<nonce>
```

- `METHOD` for WebSocket is always `GET`
- `PATH` is `/ws` or `/api/ws` (must match exactly)
- `timestamp` is Unix seconds or milliseconds
- `nonce` is a random unique string

### 3.3 Signature algorithm
- HMAC-SHA256
- Hex-encoded output (lowercase recommended)

### 3.4 Query parameters for WebSocket
Since WebSocket APIs often cannot set custom headers, use **query params**:
- `phone`
- `auth_ts`
- `auth_nonce`
- `auth_sig`

Example WebSocket URL:
```
wss://api.example.com/ws?phone=%2B37499111222&auth_ts=1700000000&auth_nonce=abc123&auth_sig=<hex>
```

### 3.5 Header alternative (native only)
If your WebSocket library supports custom headers, you can send:
- `X-User-Phone`
- `X-Auth-Timestamp`
- `X-Auth-Nonce`
- `X-Auth-Signature`

### 3.6 Timestamp rules
- Server accepts **seconds or milliseconds**.
- If `timestamp` has >10 digits, it is treated as milliseconds.
- Must be within `AUTH_HMAC_WINDOW` (default ±5 minutes).

### 3.7 Nonce rules
- Nonce must be **unique** per request.
- Server uses Redis to reject replays within the time window.

### 3.8 Security note (important)
Do **not** embed the master HMAC secret in the mobile app. It can be extracted. Best practice:
- Create a backend endpoint that issues **short-lived HMAC tokens** (or per-user signing secret) to the app.
- Or use a standard token system (JWT) and let the backend generate HMAC internally.

## 4) WebSocket Connection Flow
1. Generate `timestamp` + `nonce`.
2. Compute HMAC signature.
3. Connect to `wss://.../ws` with `phone` + auth params.
4. Wait for `connected` event.

## 5) Client -> Server Events (JSON)

### 5.1 Send message
```json
{"event":"client.message","text":"call taxi from home to cascade","lat":40.1872,"lng":44.5152,"request_id":"uuid"}
```
Alternate: `event: "message"`

If `request_id` is omitted, server generates one.

### 5.2 Reset chat (start new session)
```json
{"event":"client.reset"}
```
Alternate: `event: "reset"`

### 5.3 Ping (optional)
```json
{"event":"client.ping"}
```
Alternate: `event: "ping"`

## 6) Server -> Client Events (JSON)

### 6.1 connected
```json
{
  "event":"connected",
  "timestamp":"2026-03-03T12:00:00Z",
  "user":{"id":"uuid","phone":"+374..."}
}
```

### 6.2 pong
```json
{"event":"pong","timestamp":"2026-03-03T12:00:00Z"}
```

### 6.3 assistant.message
```json
{
  "event":"assistant.message",
  "timestamp":"...",
  "request_id":"uuid",
  "transcript":"...",
  "language":"hy",
  "action":"reply_user|ask_clarification|call_taxi|...",
  "message":"...",
  "response": { ... },
  "user":{"id":"uuid","phone":"+374..."}
}
```

### 6.4 assistant.question (only when action = ask_clarification)
```json
{
  "event":"assistant.question",
  "timestamp":"...",
  "request_id":"uuid",
  "transcript":"...",
  "language":"hy",
  "action":"ask_clarification",
  "message":"...",
  "user":{"id":"uuid","phone":"+374..."}
}
```

### 6.5 assistant.error
```json
{
  "event":"assistant.error",
  "timestamp":"...",
  "message":"error text",
  "response":{"error":"..."},
  "user":{"id":"uuid","phone":"+374..."}
}
```

### 6.6 order.created
```json
{
  "event":"order.created",
  "timestamp":"...",
  "request_id":"uuid",
  "transcript":"...",
  "language":"hy",
  "user":{"id":"uuid","phone":"+374..."},
  "order":{
    "id":"uuid",
    "order_number":"ABC123",
    "from_address":"...",
    "to_address":"...",
    "status":"requested",
    "eta":"5 min",
    "created_at":"..."
  }
}
```

### 6.7 chat.reset
```json
{
  "event":"chat.reset",
  "timestamp":"...",
  "message":"reset",
  "user":{"id":"uuid","phone":"+374..."}
}
```

## 7) Example HMAC Signature (pseudo)

### Payload
```
phone = "+37499111222"
method = "GET"
path = "/ws"
ts = "1700000000"
nonce = "abc123"

payload = phone + "\n" + method + "\n" + path + "\n" + ts + "\n" + nonce
```

### Signature
```
sig = hex( HMAC_SHA256(secret, payload) )
```

Use lowercase hex.

## 8) Example URL (wss)
```
wss://api.example.com/ws?phone=%2B37499111222&auth_ts=1700000000&auth_nonce=abc123&auth_sig=<hex>
```

## 9) Troubleshooting
- `missing auth headers`: HMAC fields missing or WS path exempt removed.
- `invalid auth`: signature mismatch, timestamp out of window, or nonce reused.
- `phone mismatch`: query/header phone differs from signed phone.

---

If you want, I can add sample HMAC code for Swift (iOS) and Kotlin (Android), or enable HMAC on WS in the backend.
