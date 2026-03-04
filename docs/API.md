Taxi AI Backend API

Overview
- Voice endpoint accepts mp3 and returns short Armenian responses for taxi-only flow.
- Address endpoint allows manual add/update.
- Uses STT + LLM function calling to decide actions.
- OpenAPI spec is in openapi.yaml.

Authentication (HMAC)
- Enabled when AUTH_HMAC_SECRET is set.
- Required headers on all endpoints (except /health, /, /app, /api/webhooks/xosum):
  - X-User-Phone
  - X-Auth-Timestamp (unix seconds, as string)
  - X-Auth-Nonce (unique per request)
  - X-Auth-Signature (hex HMAC-SHA256)
- Signature payload:
  phone + "\\n" + METHOD + "\\n" + PATH + "\\n" + timestamp + "\\n" + nonce
- Signature example (pseudo):
  hex(HMAC_SHA256(AUTH_HMAC_SECRET, payload))
- Replays are blocked using nonce + timestamp window (AUTH_HMAC_WINDOW).

Endpoints
1) POST /api/voice
Headers
- X-User-Phone: user phone number

Body (multipart/form-data)
- voice: mp3 file
- lat: pickup latitude (optional)
- lng: pickup longitude (optional)

Response (example)
{
  "status": "success",
  "request_id": "...",
  "transcript": "Տաքսի կանչել տուն",
  "action": "ask_clarification",
  "message": "Տան հասցեն ասեք, խնդրում եմ։"
}

2) POST /api/address
Body (JSON)
{
  "phone": "+374...",
  "type": "home",
  "address": "...",
  "label": "home",
  "is_default": true
}

3) GET /api/user/:phone
Returns user + saved addresses.

4) POST /api/text
Headers
- X-User-Phone: user phone number

Body (JSON)
{
  "text": "Կանչել տաքսի տուն",
  "lat": 40.1872,
  "lng": 44.5152
}

5) POST /api/reset
Headers
- X-User-Phone: user phone number

Effect: clears conversation state and chat history for that user.

6) GET /api/debug/:phone
Returns a debug string with the current conversation state.

7) GET /api/transcription/:docId
Headers
- X-User-Phone: user phone number

Returns status=processing or status=ready with transcript.

8) POST /api/webhooks/xosum
Receives transcription webhook callbacks from Xosum.am.

WebSocket
- GET /ws or /api/ws upgrades to a WebSocket connection.
- Identify the user with query param phone or X-User-Phone header.
- Server pushes events after taxi order creation.
- WebSocket does not require HMAC auth.
- Optional origin allowlist via WS_ALLOWED_ORIGINS (comma-separated).

Client messages (JSON)
- Send text:
  {"event":"client.message","text":"call taxi from home to cascade","lat":40.1872,"lng":44.5152}
- Reset chat:
  {"event":"client.reset"}

Events (JSON)
1) connected
{
  "event": "connected",
  "timestamp": "2026-02-12T12:34:56Z",
  "user": {
    "id": "uuid",
    "phone": "1011"
  }
}

2) order.created
{
  "event": "order.created",
  "timestamp": "2026-02-12T12:34:56Z",
  "request_id": "uuid",
  "transcript": "call taxi from home to cascade",
  "language": "en",
  "user": {
    "id": "uuid",
    "phone": "1011"
  },
  "order": {
    "id": "uuid",
    "order_number": "ABC123",
    "from_address": "Home address",
    "to_address": "Cascade Complex, Yerevan, Armenia",
    "status": "requested",
    "eta": "5 min",
    "created_at": "2026-02-12T12:34:56Z"
  }
}

3) assistant.question
{
  "event": "assistant.question",
  "timestamp": "2026-02-12T12:34:56Z",
  "request_id": "uuid",
  "transcript": "call taxi from home to cascade",
  "language": "en",
  "action": "ask_clarification",
  "message": "Confirm the taxi ... ?",
  "user": {
    "id": "uuid",
    "phone": "1011"
  }
}

4) assistant.message
{
  "event": "assistant.message",
  "timestamp": "2026-02-12T12:34:56Z",
  "request_id": "uuid",
  "transcript": "call taxi from home to cascade",
  "language": "en",
  "action": "ask_clarification",
  "message": "Confirm the taxi ... ?",
  "response": {
    "status": "success",
    "request_id": "uuid",
    "transcript": "call taxi from home to cascade",
    "action": "ask_clarification",
    "message": "Confirm the taxi ... ?"
  },
  "user": {
    "id": "uuid",
    "phone": "1011"
  }
}

5) assistant.error
{
  "event": "assistant.error",
  "timestamp": "2026-02-12T12:34:56Z",
  "message": "failed to understand request",
  "response": {
    "error": "failed to understand request"
  },
  "user": {
    "id": "uuid",
    "phone": "1011"
  }
}

6) chat.reset
{
  "event": "chat.reset",
  "timestamp": "2026-02-12T12:34:56Z",
  "message": "reset",
  "user": {
    "id": "uuid",
    "phone": "1011"
  }
}

Environment variables
- PORT (default 8080)
- DATABASE_URL
- REDIS_URL
- AUDIO_DIR
- STT_PROVIDER: elevenlabs | google | wav | xosum | mock
- ELEVENLABS_API_KEY
- ELEVENLABS_MODEL_ID (default scribe_v1)
- ELEVENLABS_LANGUAGE_CODE (default hy)
- WAV_ACCESS_TOKEN
- WAV_PROJECT_ID
- WAV_LANGUAGE (default hy)
- WAV_NUM_SPEAKERS (default 1)
- XOSUM_API_KEY
- XOSUM_JOB_TYPE (single_voice | phone_call)
- XOSUM_WEBHOOK_SECRET
- GOOGLE_STT_API_KEY (optional)
- LLM_PROVIDER: local | openai | mock
- LOCAL_LLM_BASE_URL (default http://127.0.0.1:11434/v1)
- LOCAL_LLM_MODEL (default qwen2.5:14b-instruct)
- LOCAL_LLM_API_KEY (optional)
- LLM_TOOL_CHOICE (default auto)
- LLM_TEMPERATURE (default 0.2)
- LLM_TOP_P (default 0.9)
- LLM_MAX_TOKENS (default 256)
- OPENAI_API_KEY
- OPENAI_MODEL (default gpt-5.2-pro)
- CUSTOM_NAME_LIST_PATH (default ./data/armenian_names.txt)
- LLM_ONLY (default true)
- TAXI_PROVIDER: http | mock
- TAXI_API_BASE_URL
- TAXI_API_TOKEN
- TAXI_API_CALL_PATH (default /call)
- GOOGLE_MAPS_API_KEY
- GOOGLE_MAPS_RADIUS_METERS (default 2000)
- GOOGLE_MAPS_DEFAULT_LAT (default 40.1872)
- GOOGLE_MAPS_DEFAULT_LNG (default 44.5152)
- MAPBOX_ACCESS_TOKEN (optional)
- MAX_ADDRESSES_PER_USER (default 10)
- ALLOW_TEST_SEED (default false)
- CONVERSATION_TTL (default 15m)
- REQUEST_TIMEOUT (default 20s)
- AUTH_HMAC_SECRET
- AUTH_HMAC_WINDOW (default 5m)
- WS_ALLOWED_ORIGINS (comma-separated, optional)

Notes
- Armenian STT uses language code hy.
- Conversation state is stored in Redis by user id.
