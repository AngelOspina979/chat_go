# Requirements Document

## Introduction

GoChat is a real-time chat application built with Go and the WebSocket protocol (gorilla/websocket). The system follows a Hub-and-Spoke architecture: a single Hub goroutine serializes all state events (registration, deregistration, broadcast) using typed channels, while each connected client runs two dedicated goroutines (ReadPump / WritePump). The feature set to be implemented extends the existing core with message persistence, message history on join, typing indicators, private messaging, automatic client reconnection, per-client rate limiting, origin validation, robust error handling, and comprehensive test coverage.

## Glossary

- **Hub**: The central goroutine that manages all connected clients, rooms, and message routing. The sole writer of the `Rooms` map, eliminating the need for mutexes on that structure.
- **Client**: A struct representing one active WebSocket connection. Each Client owns a `Send` channel and two goroutines: ReadPump and WritePump.
- **ReadPump**: The goroutine that reads incoming WebSocket frames from the browser, validates them, applies rate limiting, and forwards messages to the Hub.
- **WritePump**: The goroutine that reads from the Client's `Send` channel and writes serialized JSON frames to the browser. Also sends periodic pings.
- **MessageStore**: The interface that abstracts message persistence. Implementations include `InMemoryStore` and future `SQLiteStore`.
- **InMemoryStore**: The in-memory implementation of `MessageStore`, backed by a slice protected with `sync.RWMutex`.
- **RateLimiter**: A per-client token-bucket limiter from `golang.org/x/time/rate` that enforces a maximum message rate.
- **OriginValidator**: A middleware function that checks the HTTP `Origin` header during the WebSocket upgrade and rejects disallowed origins.
- **Room**: A named chat space identified by a string. Multiple clients can join the same room.
- **Broadcast**: A message sent to all clients in a room.
- **Private_Message**: A message routed only to a specific recipient and the sender within the same room.
- **Typing_Indicator**: A transient signal broadcast to all room members except the sender to indicate that a user is composing a message.
- **History**: The last N persisted messages for a room, delivered to a client immediately upon joining.
- **Canonical_Key**: A deterministic string key derived from two usernames in lexicographic order, used to store private message history symmetrically.
- **Backoff**: The delay before a reconnection attempt, computed as `min(30000ms, 1000ms × 2^attempt)` plus a random jitter of 0–1000ms.
- **Send_Channel**: The buffered channel (capacity 256) through which the Hub delivers messages to a Client's WritePump.

---

## Requirements

### Requirement 1: WebSocket Connection Establishment

**User Story:** As a user, I want to connect to the chat server by providing a username and room name, so that I can participate in real-time conversations.

#### Acceptance Criteria

1. WHEN a client sends an HTTP GET request to `/ws` with a non-empty `username` query parameter, THE Handler SHALL upgrade the connection to WebSocket and register the client with the Hub.
2. WHEN a client sends an HTTP GET request to `/ws` with an empty or missing `username` query parameter, THE Handler SHALL respond with HTTP 400 Bad Request and reject the upgrade.
3. WHEN a client sends an HTTP GET request to `/ws` without a `room` query parameter, THE Handler SHALL assign the client to the room named `"General"`.
4. WHEN a client attempts to connect with a `username` that is already in use in the target room (case-sensitive, exact match), THE Handler SHALL respond with HTTP 409 Conflict and reject the upgrade; usernames are limited to 50 characters and must not contain control characters.
5. WHEN the WebSocket upgrade succeeds, THE Handler SHALL start a WritePump goroutine and a ReadPump goroutine for the new Client; WHEN either pump goroutine exits, THE Handler SHALL ensure the other pump goroutine is also terminated and the WebSocket connection is closed.
6. WHEN a Client successfully connects, THE Hub SHALL broadcast a `"join"` message to all clients in the room, including the newly connected client.

---

### Requirement 2: Origin Validation

**User Story:** As a system operator, I want the server to validate the HTTP `Origin` header during WebSocket upgrades, so that connections from unauthorized domains are rejected in production.

#### Acceptance Criteria

1. WHEN the `ALLOWED_ORIGINS` configuration contains one or more specific origin values and a client's `Origin` header exactly matches one of them (case-sensitive, full scheme+host+port string comparison), THE OriginValidator SHALL permit the WebSocket upgrade.
2. WHEN the `ALLOWED_ORIGINS` configuration contains one or more specific origin values and a client's `Origin` header does not exactly match any of them, THE OriginValidator SHALL cause the upgrader to respond with HTTP 403 Forbidden, even if the `ALLOWED_ORIGINS` configuration also contains the wildcard value `"*"`.
3. WHERE the `ALLOWED_ORIGINS` configuration contains only the wildcard value `"*"`, THE OriginValidator SHALL permit WebSocket upgrades regardless of the value of the `Origin` header, including requests where the `Origin` header is absent.
4. IF the `ALLOWED_ORIGINS` configuration is empty or not set, THEN THE OriginValidator SHALL cause the upgrader to respond with HTTP 403 Forbidden for every incoming WebSocket upgrade request.
5. IF a client's `Origin` header is absent and the `ALLOWED_ORIGINS` configuration contains one or more specific origin values, THEN THE OriginValidator SHALL cause the upgrader to respond with HTTP 403 Forbidden.
6. THE OriginValidator SHALL evaluate the `Origin` header on every incoming WebSocket upgrade request before the upgrade is completed.

---

### Requirement 3: Hub Room and Client Management

**User Story:** As a developer, I want the Hub to manage rooms and clients reliably, so that the system correctly tracks who is connected and where.

#### Acceptance Criteria

1. WHEN a Client is registered, THE Hub SHALL add the Client to the `Rooms` map under the Client's room name, creating the room entry if it does not already exist.
2. WHEN a Client is unregistered, THE Hub SHALL remove the Client from the `Rooms` map, close the Client's `Send` channel, and delete the room entry if no clients remain; IF the Client is not present in the `Rooms` map at the time of unregistration, THE Hub SHALL take no action.
3. WHILE the Hub is running, THE Hub SHALL process all Register, Unregister, and Broadcast channel events sequentially in a single goroutine.
4. THE Hub SHALL expose an `IsUsernameTaken(room, username string) bool` method that returns `true` if a client with that username is already registered in the specified room, and `false` if the room does not exist or no client with that username is registered in it.
5. THE Hub SHALL expose an `ActiveRooms() []string` method that returns the names of all rooms that currently have at least one connected client.

---

### Requirement 4: Join and Leave Notifications

**User Story:** As a chat participant, I want to be notified when users join or leave my room, so that I always know who is present.

#### Acceptance Criteria

1. WHEN a Client is registered, THE Hub SHALL broadcast a message of type `"join"` to all clients in the room (including the newly registered client), where the `users` field contains the complete list of connected usernames in the room at the moment of broadcast, including the joining client's username.
2. WHEN a Client is unregistered and at least one other client remains in the room, THE Hub SHALL broadcast a message of type `"leave"` to the remaining clients, where the `users` field contains the list of connected usernames after the departing client has been removed.
3. WHEN a Client is registered, THE Hub SHALL deliver all history messages to the new Client before sending the `"join"` broadcast to the room.

---

### Requirement 5: Chat Message Broadcast

**User Story:** As a chat participant, I want messages I send to be delivered to everyone in my room in real time, so that we can have a group conversation.

#### Acceptance Criteria

1. WHEN a Client sends a message of type `"chat"` with a non-empty `content` field of at most 500 characters, THE Hub SHALL broadcast the message to all clients currently in the same room, including the sender.
2. WHEN a chat message is broadcast, THE Hub SHALL persist the message in the MessageStore before delivering it to any client.
3. WHEN the MessageStore returns an error while persisting a chat message, THE Hub SHALL NOT deliver the message to any client and SHALL send a message of type `"error"` to the sender.
4. THE Hub SHALL set the `username`, `room`, and `timestamp` fields of every outgoing chat message to the server-authoritative values, ignoring any values supplied by the client.

---

### Requirement 6: Message Persistence and History

**User Story:** As a chat participant, I want to see recent messages when I join a room, so that I have context for the ongoing conversation.

#### Acceptance Criteria

1. WHEN a Client joins a room, THE Hub SHALL retrieve the last 50 messages for that room from the MessageStore and deliver them to the Client as individual messages of type `"history"`, each containing the `username`, `content`, `timestamp`, and `room` fields of the original message.
2. IF the room has fewer than 50 persisted messages, THEN THE Hub SHALL deliver all available messages.
3. WHEN the Hub broadcasts a chat message, THE Hub SHALL call `MessageStore.Save` with that message before delivering it to any client.
4. THE MessageStore SHALL persist chat messages in ascending chronological order (oldest first) and return them in the same order from `LoadHistory`.
5. WHILE the InMemoryStore is in use, THE InMemoryStore SHALL retain at most `maxPerRoom` messages per room, where `maxPerRoom` is a configurable value in the range [1, 10000] with a default of 500.
6. WHEN a new message is saved to the InMemoryStore and the room's message count would exceed `maxPerRoom`, THE InMemoryStore SHALL discard the oldest message in that room before storing the new one.
7. THE InMemoryStore SHALL maintain the invariant that for any room, the number of stored messages never exceeds `maxPerRoom` after any Save operation.

---

### Requirement 7: Typing Indicators

**User Story:** As a chat participant, I want to see when another user is typing, so that I know a message is coming.

#### Acceptance Criteria

1. WHEN a Client sends a message of type `"typing"`, THE ReadPump SHALL preserve the `type` field as `"typing"` and forward it to the Hub, which SHALL broadcast it to all other clients in the room, excluding the sender.
2. THE Hub SHALL NOT persist typing indicator messages in the MessageStore.
3. THE Hub SHALL NOT include messages of type `"typing"` in the history delivered to a Client on join.
4. WHEN a Client that has sent a `"typing"` message disconnects, THE Hub SHALL broadcast a `"leave"` message to the room, which clients SHALL use to clear any stale typing indicator for that user.

---

### Requirement 8: Private Messages

**User Story:** As a chat participant, I want to send a private message to another user in my room, so that we can have a one-on-one conversation.

#### Acceptance Criteria

1. WHEN a Client sends a message of type `"private"` with a non-empty `to` field and a non-empty `content` field, THE Hub SHALL deliver the message only to the recipient Client and echo it back to the sender Client.
2. WHEN a Client sends a private message and the `to` field names a user who is not currently connected in the same room, THE Hub SHALL silently discard the message without notifying the sender.
3. WHEN a Client sends a valid private message, THE Hub SHALL persist the message in the MessageStore using the Canonical_Key derived from the sender's and recipient's usernames before delivering it.
4. THE InMemoryStore SHALL store and retrieve private messages using the same Canonical_Key regardless of the order of the two usernames (i.e., `canonicalKey(a, b) == canonicalKey(b, a)` for all non-empty username strings `a` and `b`).
5. WHEN a Client sends a message of type `"private"` with an empty `to` field, THE ReadPump SHALL discard the message without forwarding it to the Hub.
6. WHEN a Client sends a private message where the `to` field equals the sender's own username, THE Hub SHALL silently discard the message.

---

### Requirement 9: Message Validation

**User Story:** As a system operator, I want the server to validate all incoming messages, so that malformed or abusive content does not reach other users.

#### Acceptance Criteria

1. WHEN a Client sends a message of type `"chat"` or `"private"` with a `content` field that is empty or contains only whitespace characters, THE ReadPump SHALL discard the message without forwarding it to the Hub.
2. WHEN a Client sends a message whose `content` field exceeds 500 characters, THE ReadPump SHALL discard the message without forwarding it to the Hub.
3. WHEN a Client sends a WebSocket frame that cannot be deserialized as valid JSON into a Message struct, THE ReadPump SHALL skip the frame and continue reading.
4. THE ReadPump SHALL always overwrite the `username`, `room`, `timestamp`, and `type` fields with server-authoritative values before forwarding any message to the Hub.

---

### Requirement 10: Rate Limiting

**User Story:** As a system operator, I want each client to be limited in how many messages it can send per second, so that no single user can flood the chat.

#### Acceptance Criteria

1. WHEN a Client connects, THE Client SHALL be initialized with a rate limiter configured to allow a sustained rate of 5 messages per second with a burst capacity of 10 messages.
2. WHEN a Client's rate limiter does not allow a message (quota exceeded), THE ReadPump SHALL send a message of type `"error"` to the Client with a content string indicating that the rate limit has been exceeded, and SHALL NOT forward the message to the Hub.
3. WHEN a Client's rate limiter does not allow a message, THE ReadPump SHALL NOT close the Client's connection.
4. WHEN a Client sends more than 10 messages within a 1-second window, THE ReadPump SHALL return at least one `"error"` message to that Client before the rate limit window resets.

---

### Requirement 11: Keep-Alive and Connection Health

**User Story:** As a system operator, I want the server to detect and clean up dead connections, so that stale clients do not consume resources.

#### Acceptance Criteria

1. THE WritePump SHALL send a WebSocket Ping frame to the client every 54 seconds, with a write deadline of 10 seconds for the Ping frame itself.
2. WHEN a Pong frame is received, THE ReadPump SHALL reset the read deadline to 60 seconds from the current time.
3. WHEN the WritePump fails to write a Ping frame within the 10-second write deadline, THE WritePump SHALL terminate and close the WebSocket connection.
4. WHEN a Client's `Send` channel is full (capacity 256 reached), THE Hub SHALL close the channel and remove the Client from the room without blocking the broadcast loop.
5. WHEN `conn.ReadMessage()` returns an error that is not a normal WebSocket close (codes 1000 or 1001), THE ReadPump SHALL write a log entry to the server log containing the error detail before triggering the unregister defer.
6. WHEN `conn.ReadMessage()` returns a normal close error (code 1000 or 1001), THE ReadPump SHALL trigger the unregister defer without logging an error.

---

### Requirement 12: Automatic Client Reconnection

**User Story:** As a chat user, I want the browser client to automatically reconnect if the connection drops unexpectedly, so that I do not have to manually reload the page.

#### Acceptance Criteria

1. WHEN the WebSocket connection closes with a code other than 1000, THE Browser_Client SHALL update the UI status indicator to "disconnected" and schedule a reconnection attempt using exponential backoff.
2. THE Browser_Client SHALL compute the reconnection delay as `min(30000, 1000 × 2^attempt)` milliseconds plus a random jitter between 0 and 1000 milliseconds.
3. WHEN the WebSocket connection closes with code 1000 (intentional disconnect), THE Browser_Client SHALL NOT schedule a reconnection attempt and SHALL cancel any pending reconnection timers.
4. WHEN a reconnection attempt succeeds, THE Browser_Client SHALL reset the attempt counter to 0 and display a system message indicating successful reconnection.
5. WHEN the number of failed reconnection attempts reaches 10, THE Browser_Client SHALL stop attempting to reconnect and display a message instructing the user to reload the page.
6. THE Browser_Client SHALL disable the message input field while a reconnection attempt is in progress and re-enable it upon successful reconnection.
7. THE Browser_Client SHALL compute a reconnection delay that is always greater than or equal to 1000 milliseconds and less than or equal to 31000 milliseconds for any attempt value in the range [0, 9].

---

### Requirement 13: REST API Endpoints

**User Story:** As a developer or operator, I want REST endpoints for room discovery and health checks, so that I can monitor and integrate with the chat server.

#### Acceptance Criteria

1. WHEN a client sends an HTTP GET request to `/api/rooms`, THE Handler SHALL respond with HTTP 200 and a JSON body containing an array of objects, each with a `name` field (string) and a `users` field (integer count of connected clients) for every currently active room.
2. WHEN a client sends an HTTP GET request to `/api/health`, THE Handler SHALL respond with HTTP 200, a `Content-Type: application/json` header, and the JSON body `{"status":"ok","app":"chat-app"}`.
3. WHEN a client sends an HTTP GET request to `/`, THE Handler SHALL serve the static HTML frontend from the `static/` directory.
4. WHEN a client sends an HTTP request to `/api/rooms` or `/api/health` using a method other than GET, THE Handler SHALL respond with HTTP 405 Method Not Allowed.

---

### Requirement 14: Message Model Integrity

**User Story:** As a developer, I want the Message model to carry all necessary fields for routing, display, and deduplication, so that clients can render messages correctly and the system can avoid duplicates.

#### Acceptance Criteria

1. THE Message struct SHALL include the fields: `type` (string), `username` (string), `content` (string), `room` (string), `timestamp` (time.Time), `users` ([]string, omitempty), `to` (string, omitempty), `private` (bool, omitempty), and `id` (string, omitempty).
2. THE system SHALL support the following message types: `"chat"`, `"join"`, `"leave"`, `"users"`, `"error"`, `"typing"`, `"private"`, and `"history"`.
3. WHEN the Hub assigns an `id` to a chat or private message, THE Hub SHALL generate a UUID v4 value that is unique across all messages within the current process lifetime, and SHALL assign the ID before broadcasting or delivering the message.
4. WHEN a message of type `"join"`, `"leave"`, or `"users"` is sent, THE Message SHALL include the current list of connected usernames in the `users` field; the order of usernames in the list is unspecified.
5. WHEN a message of type `"typing"` or `"history"` is sent, THE Message SHALL include at minimum the `type`, `username`, `content`, `room`, and `timestamp` fields.

---

### Requirement 15: Property-Based and Integration Testing

**User Story:** As a developer, I want the system to be covered by property-based and integration tests, so that correctness is verified across a wide range of inputs and concurrent scenarios.

#### Acceptance Criteria

1. THE test suite SHALL include property-based tests using `pgregory.net/rapid` that verify the following properties:
   - For any sequence of N chat messages saved to the InMemoryStore, `LoadHistory` returns them in ascending chronological order (oldest first).
   - For any pair of non-empty usernames `(a, b)`, `canonicalKey(a, b)` equals `canonicalKey(b, a)`.
   - For any client sending more than 10 messages within a 1-second window (the burst capacity), at least one `"error"` message of type rate-limit is returned.
   - For any attempt value in [0, 9], the computed reconnection backoff delay is within [1000ms, 31000ms].
2. THE test suite SHALL include integration tests that start a real HTTP test server, connect two or more WebSocket clients, and verify that each receiving client gets a message with the matching `type`, sender `username`, and `content` for chat, join/leave, typing, and private message flows.
3. THE test suite SHALL include unit tests for `Hub` registration/deregistration (including double-unregister), `InMemoryStore` save/load (including empty-store boundary), `OriginValidator` (both allow and reject paths), and `RateLimiter` behavior (both allow and block paths).
