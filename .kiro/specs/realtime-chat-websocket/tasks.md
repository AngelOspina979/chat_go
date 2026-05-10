# Implementation Plan: realtime-chat-websocket

## Overview

Extend the existing GoChat application by layering in message persistence, private messaging, typing indicators, rate limiting, origin validation, robust error handling, frontend auto-reconnect, and comprehensive test coverage. All foundational pieces (models, store, hub wiring) are built first so that every subsequent feature has a stable base to build on.

## Tasks

- [x] 1. Extend Message model and add new dependencies
  - [x] 1.1 Add `TypeTyping`, `TypePrivate`, and `TypeHistory` constants to `internal/models/models.go`
    - Extend the `MessageType` const block with the three new values
    - _Requirements: 14.2_
  - [x] 1.2 Add `To`, `Private`, and `ID` fields to the `Message` struct
    - `To string \`json:"to,omitempty"\``
    - `Private bool \`json:"private,omitempty"\``
    - `ID string \`json:"id,omitempty"\``
    - _Requirements: 14.1_
  - [x] 1.3 Add new module dependencies to `go.mod` / `go.sum`
    - Run `go get golang.org/x/time/rate` (rate limiting)
    - Run `go get github.com/google/uuid@v1.4.0` (UUID generation)
    - Run `go get pgregory.net/rapid` (property-based testing)
    - _Requirements: 10.1, 14.3, 15.1_

- [x] 2. Implement MessageStore interface and InMemoryStore
  - [x] 2.1 Create `internal/store/store.go` with the `MessageStore` interface
    - Define `Save(ctx context.Context, msg models.Message) error`
    - Define `LoadHistory(ctx context.Context, room string, limit int) ([]models.Message, error)`
    - Define `LoadPrivateHistory(ctx context.Context, userA, userB string, limit int) ([]models.Message, error)`
    - _Requirements: 6.3, 6.4, 8.3_
  - [x] 2.2 Implement `InMemoryStore` in `internal/store/memory.go`
    - Fields: `mu sync.RWMutex`, `rooms map[string][]models.Message`, `privates map[string][]models.Message`, `maxPerRoom int`
    - `NewInMemoryStore(maxPerRoom int) *InMemoryStore` — default 500 when ≤ 0
    - `Save`: lock, append to rooms or privates[canonicalKey], trim oldest when over cap
    - `LoadHistory`: RLock, return last `limit` messages in chronological order
    - `LoadPrivateHistory`: RLock, return last `limit` messages for canonicalKey(userA, userB)
    - _Requirements: 6.4, 6.5, 6.6, 6.7, 8.3, 8.4_
  - [x] 2.3 Implement `canonicalKey(a, b string) string` in `internal/store/memory.go`
    - Return `a + ":" + b` when `a <= b`, else `b + ":" + a`
    - _Requirements: 8.4_
  - [ ]* 2.4 Write property tests for `InMemoryStore` and `canonicalKey`
    - **Property 1: Chronological order** — for any sequence of N chat messages saved, `LoadHistory` returns them oldest-first
    - **Validates: Requirements 6.4, 15.1**
    - **Property 2: Canonical key symmetry** — for any pair of non-empty usernames `(a, b)`, `canonicalKey(a, b) == canonicalKey(b, a)`
    - **Validates: Requirements 8.4, 15.1**
    - **Property 3: maxPerRoom cap invariant** — after any Save, `len(rooms[room]) <= maxPerRoom`
    - **Validates: Requirements 6.5, 6.6, 6.7, 15.1**
    - Use `pgregory.net/rapid`; place tests in `internal/store/memory_prop_test.go`
  - [ ]* 2.5 Write unit tests for `InMemoryStore`
    - `TestInMemoryStore_Save_and_LoadHistory`: save N messages, verify count and order
    - `TestInMemoryStore_CapEnforced`: save maxPerRoom+1 messages, verify oldest is dropped
    - `TestInMemoryStore_EmptyStore`: LoadHistory on empty store returns empty slice, no error
    - `TestInMemoryStore_PrivateHistory`: save private messages, verify LoadPrivateHistory returns them
    - `TestCanonicalKey_Symmetry`: canonicalKey("alice","bob") == canonicalKey("bob","alice")
    - Place tests in `internal/store/memory_test.go`
    - _Requirements: 6.4, 6.5, 6.6, 6.7, 8.4, 15.3_

- [x] 3. Implement OriginValidator middleware
  - [x] 3.1 Create `internal/middleware/origin.go` with `NewOriginValidator`
    - Signature: `func NewOriginValidator(allowedOrigins []string) func(r *http.Request) bool`
    - If `allowedOrigins` is empty → always return false (403)
    - If `allowedOrigins` contains only `"*"` → always return true
    - If `allowedOrigins` contains `"*"` alongside specific origins → specific origins take precedence; `"*"` is ignored (reject non-matching)
    - Otherwise → return true only if `r.Header.Get("Origin")` exactly matches one entry
    - _Requirements: 2.1, 2.2, 2.3, 2.4, 2.5, 2.6_
  - [ ]* 3.2 Write unit tests for `OriginValidator`
    - `TestOriginValidator_AllowsMatchingOrigin`
    - `TestOriginValidator_RejectsNonMatchingOrigin`
    - `TestOriginValidator_WildcardAllowsAll`
    - `TestOriginValidator_EmptyConfigRejectsAll`
    - `TestOriginValidator_AbsentOriginHeaderRejected`
    - Place tests in `internal/middleware/origin_test.go`
    - _Requirements: 2.1, 2.2, 2.3, 2.4, 2.5, 15.3_

- [x] 4. Wire Hub to MessageStore and add Private channel
  - [x] 4.1 Refactor `Hub` struct and `NewHub` in `internal/hub/hub.go`
    - Add `store store.MessageStore` field and `Private chan models.Message` channel
    - Change `NewHub()` to `NewHub(store store.MessageStore) *Hub`; initialize `Private` channel (buffered 256)
    - _Requirements: 3.1, 3.2, 3.3, 5.2, 8.1_
  - [x] 4.2 Update `Hub.Run()` to handle history delivery, message persistence, and typing exclusion
    - On `Register`: call `store.LoadHistory(ctx, room, 50)` and send each message to `client.Send` before broadcasting the join message; assign UUID to join message
    - On `Broadcast` for `TypeChat`: call `store.Save(msg)` before `broadcastToRoom`; if Save returns error, send `TypeError` to sender only, skip broadcast
    - On `Broadcast` for `TypeTyping`: call `broadcastToRoomExcept(room, msg, sender)` — do NOT persist
    - On `Broadcast` for all other types: call `broadcastToRoom` as before
    - _Requirements: 4.3, 5.2, 5.3, 6.1, 6.2, 6.3, 7.1, 7.2_
  - [x] 4.3 Add `Private` channel handler in `Hub.Run()`
    - On `Private`: call `store.Save(msg)`, then `findClientByUsername` for recipient and sender; deliver to each if non-nil; silently discard if recipient not found or recipient == sender
    - _Requirements: 8.1, 8.2, 8.3, 8.6_
  - [x] 4.4 Implement `broadcastToRoomExcept` in `internal/hub/hub.go`
    - Same as `broadcastToRoom` but skips the `exclude *Client`
    - _Requirements: 7.1_
  - [x] 4.5 Implement `findClientByUsername(room, username string) *Client` in `internal/hub/helpers.go`
    - Iterate `h.Rooms[room]`, return first client whose `Username` matches; return nil if not found
    - _Requirements: 8.1, 8.2_
  - [x] 4.6 Update `ActiveRooms()` in `internal/hub/helpers.go` to return `[]map[string]interface{}` with `name` and `users` (integer count)
    - _Requirements: 13.1_
  - [ ]* 4.7 Write unit tests for Hub registration, deregistration, and broadcast
    - `TestHub_Register_AddsClientToRoom`
    - `TestHub_Unregister_RemovesClientAndClosesChannel`
    - `TestHub_Unregister_DoubleUnregisterIsNoop`
    - `TestHub_BroadcastToRoom_AllClientsReceive`
    - `TestHub_TypingExcludesSender`
    - `TestHub_PrivateMessage_OnlyRecipientAndSenderReceive`
    - `TestHub_PrivateMessage_UnknownRecipientDiscarded`
    - `TestHub_PrivateMessage_SelfMessageDiscarded`
    - `TestHub_HistoryDeliveredBeforeJoin`
    - Place tests in `internal/hub/hub_test.go`; use a mock `MessageStore`
    - _Requirements: 3.1, 3.2, 4.1, 4.2, 4.3, 5.1, 5.2, 7.1, 8.1, 8.2, 8.6, 15.3_

- [x] 5. Checkpoint — ensure all tests pass
  - Run `go test ./...` and confirm all tests pass. Ask the user if any questions arise before continuing.

- [x] 6. Improve Client with rate limiting and ReadPump validation
  - [x] 6.1 Add `rateLimiter *rate.Limiter` field to `Client` struct in `internal/hub/client.go`
    - Import `golang.org/x/time/rate`
    - _Requirements: 10.1_
  - [x] 6.2 Update `ReadPump` in `internal/hub/client.go` with full validation and routing
    - Validate `content` not empty/whitespace for `TypeChat` and `TypePrivate`; discard silently
    - Validate `content` length ≤ 500 chars; discard silently
    - Validate `to` not empty for `TypePrivate`; discard silently
    - Check `rateLimiter.Allow()`; if false, send `TypeError` to `client.Send`, do NOT close connection
    - Assign `msg.ID = uuid.New().String()` before routing
    - Route `TypePrivate` → `c.Hub.Private <- msg`
    - Route `TypeTyping` → `c.Hub.Broadcast <- msg` (preserve type)
    - Route everything else → `c.Hub.Broadcast <- msg` with `msg.Type = TypeChat`
    - Distinguish normal close (`websocket.IsCloseError(err, 1000, 1001)`) vs unexpected error: log only on unexpected
    - _Requirements: 9.1, 9.2, 9.3, 9.4, 10.2, 10.3, 11.5, 11.6, 14.3_
  - [ ]* 6.3 Write unit tests for rate limiter behavior
    - `TestRateLimiter_AllowsUnderBurst`: send 10 messages, all allowed
    - `TestRateLimiter_BlocksOverBurst`: send 11 messages in <1s, at least one error returned
    - Place tests in `internal/hub/ratelimit_test.go`
    - _Requirements: 10.1, 10.2, 10.3, 10.4, 15.3_
  - [ ]* 6.4 Write property test for rate limiter
    - **Property 4: Rate limit enforcement** — for any client sending more than 10 messages within a 1-second window, at least one `"error"` message is returned
    - **Validates: Requirements 10.4, 15.1**
    - Place in `internal/hub/ratelimit_prop_test.go`; use `pgregory.net/rapid`

- [x] 7. Update ServeWS handler and wire OriginValidator
  - [x] 7.1 Update `internal/handlers/ws.go` to read `ALLOWED_ORIGINS` env var and wire `NewOriginValidator`
    - Read `os.Getenv("ALLOWED_ORIGINS")`, split by comma, trim spaces
    - Set `upgrader.CheckOrigin = middleware.NewOriginValidator(allowedOrigins)`
    - _Requirements: 2.1, 2.2, 2.3, 2.4, 2.5, 2.6_
  - [x] 7.2 Update `ServeWS` to initialize `Client` with `rateLimiter` and validate username constraints
    - `rateLimiter: rate.NewLimiter(rate.Limit(5), 10)`
    - Reject username longer than 50 characters with HTTP 400
    - Reject username containing control characters with HTTP 400
    - _Requirements: 1.1, 1.2, 1.4, 10.1_
  - [x] 7.3 Fix `RoomsHandler` to return array of `{name, users}` objects and add 405 guard
    - Call `h.Hub.ActiveRooms()` which now returns `[]map[string]interface{}`
    - Respond with JSON array (not wrapped object)
    - Return HTTP 405 for non-GET requests
    - _Requirements: 13.1, 13.4_
  - [x] 7.4 Fix `/api/health` handler in `cmd/main.go` to set `Content-Type: application/json` and add 405 guard
    - Set `w.Header().Set("Content-Type", "application/json")` before writing body
    - Return HTTP 405 for non-GET requests
    - _Requirements: 13.2, 13.4_
  - [x] 7.5 Update `cmd/main.go` to create `InMemoryStore` and pass it to `NewHub`
    - `store := store.NewInMemoryStore(500)`
    - `h := hub.NewHub(store)`
    - _Requirements: 3.1, 6.5_

- [x] 8. Implement frontend features in `static/index.html`
  - [x] 8.1 Add auto-reconnect with exponential backoff and jitter
    - On `ws.onclose` with code ≠ 1000: compute `delay = min(30000, 1000 * 2^attempt) + random(0,1000)`, increment attempt, call `setTimeout(connect, delay)`
    - On `ws.onopen`: reset attempt to 0, show "Reconectado ✓" system message
    - Stop after 10 failed attempts; show "No se pudo reconectar. Recarga la página."
    - On `ws.onclose` with code 1000: do NOT reconnect, cancel any pending timer
    - _Requirements: 12.1, 12.2, 12.3, 12.4, 12.5, 12.7_
  - [x] 8.2 Disable/enable message input during reconnect
    - Set `msgInput.disabled = true` when reconnecting; set `false` on successful reconnect
    - _Requirements: 12.6_
  - [x] 8.3 Add connection status indicator to the UI
    - Show a visual badge (e.g., colored dot + label) that reflects "connected" / "disconnected" / "reconnecting" states
    - _Requirements: 12.1, 12.4_
  - [x] 8.4 Handle `"history"` message type in the JS message handler
    - Render history messages with a distinct visual style (e.g., muted color) to distinguish them from live messages
    - _Requirements: 6.1_
  - [x] 8.5 Add typing indicator UI
    - On `input` event: send `{type:"typing"}` if `ws.readyState === WebSocket.OPEN`
    - On receiving `{type:"typing"}`: show `"<username> está escribiendo..."` indicator; auto-hide after 2 seconds of no new typing event from that user
    - _Requirements: 7.1, 7.4_
  - [x] 8.6 Add private message UI
    - Allow sending `{type:"private", to:"<username>", content:"..."}` (e.g., via `/pm <username> <message>` command or a dedicated input)
    - Render received `{type:"private"}` messages with a distinct bubble style
    - _Requirements: 8.1_
  - [ ]* 8.7 Write property test for reconnection backoff formula
    - **Property 5: Backoff bounds** — for any attempt value in [0, 9], `min(30000, 1000 * 2^attempt) + jitter` is in [1000ms, 31000ms]
    - **Validates: Requirements 12.2, 12.7, 15.1**
    - Implement as a Go test in `internal/backoff/backoff_test.go` with a pure `ComputeBackoff(attempt int) int` helper extracted to `internal/backoff/backoff.go`

- [x] 9. Checkpoint — ensure all tests pass
  - Run `go test ./...` and confirm all tests pass. Ask the user if any questions arise before continuing.

- [x] 10. Integration tests
  - [x] 10.1 Create `internal/integration/chat_test.go` with full-flow integration tests
    - `TestIntegration_TwoClients_ChatBroadcast`: start `httptest.Server`, connect two WS clients, send chat message, verify both receive it with correct `type`, `username`, `content`
    - `TestIntegration_JoinLeave_Notifications`: connect client A, connect client B, verify A receives join notification for B; disconnect B, verify A receives leave notification
    - `TestIntegration_TypingIndicator`: client A sends typing, verify client B receives it but client A does not
    - `TestIntegration_PrivateMessage`: client A sends private to B, verify B receives it and A receives echo; verify client C does NOT receive it
    - `TestIntegration_History_OnJoin`: save messages via store, connect new client, verify history messages arrive before join broadcast
    - `TestIntegration_OriginValidator_Rejects`: configure validator with specific origin, connect with wrong origin, verify HTTP 403
    - _Requirements: 1.1, 4.1, 4.2, 5.1, 7.1, 8.1, 6.1, 2.2, 15.2_
  - [ ]* 10.2 Write integration test for rate limiting
    - `TestIntegration_RateLimit_ErrorOnExceed`: connect one client, send 11 messages rapidly, verify at least one `"error"` response is received
    - _Requirements: 10.4, 15.2_

- [x] 11. Final checkpoint — ensure all tests pass
  - Run `go test ./...` and confirm all tests pass. Ask the user if any questions arise before continuing.

## Notes

- Tasks marked with `*` are optional and can be skipped for a faster MVP
- Each task references specific requirements for traceability
- Checkpoints (tasks 5, 9, 11) ensure incremental validation at natural boundaries
- Property tests use `pgregory.net/rapid` as specified in the design document
- The design document uses pseudocode for algorithms but the implementation language is Go throughout (gorilla/websocket, golang.org/x/time/rate, uuid, rapid are all Go packages)
- `broadcastToRoomExcept` is needed for typing indicators (task 4.4) before client routing is updated (task 6.2)
- The backoff formula helper (task 8.7) is extracted to a pure Go function so it can be property-tested without a browser

## Task Dependency Graph

```json
{
  "waves": [
    { "id": 0, "tasks": ["1.1", "1.2", "1.3"] },
    { "id": 1, "tasks": ["2.1", "3.1"] },
    { "id": 2, "tasks": ["2.2", "2.3"] },
    { "id": 3, "tasks": ["2.4", "2.5", "3.2", "4.1"] },
    { "id": 4, "tasks": ["4.2", "4.3", "4.4", "4.5", "4.6"] },
    { "id": 5, "tasks": ["4.7", "6.1"] },
    { "id": 6, "tasks": ["6.2"] },
    { "id": 7, "tasks": ["6.3", "6.4", "7.1", "7.2", "7.3", "7.4", "7.5"] },
    { "id": 8, "tasks": ["8.1", "8.2", "8.3", "8.4", "8.5", "8.6"] },
    { "id": 9, "tasks": ["8.7"] },
    { "id": 10, "tasks": ["10.1", "10.2"] }
  ]
}
```
