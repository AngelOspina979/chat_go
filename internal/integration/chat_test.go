package integration_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"chat-app/internal/handlers"
	"chat-app/internal/hub"
	"chat-app/internal/models"
	"chat-app/internal/store"

	"github.com/gorilla/websocket"
)

// newTestServer creates a test HTTP server backed by a real Hub and InMemoryStore.
// allowedOrigins is set via the ALLOWED_ORIGINS env var before constructing the handler.
func newTestServer(t *testing.T, allowedOrigins []string) (*httptest.Server, *hub.Hub) {
	t.Helper()

	os.Setenv("ALLOWED_ORIGINS", strings.Join(allowedOrigins, ","))
	t.Cleanup(func() { os.Unsetenv("ALLOWED_ORIGINS") })

	msgStore := store.NewInMemoryStore(500)
	h := hub.NewHub(msgStore)
	go h.Run()

	chatHandler := handlers.NewChatHandler(h)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", chatHandler.ServeWS)

	srv := httptest.NewServer(mux)
	t.Cleanup(func() { srv.Close() })
	return srv, h
}

// connectWS dials the test server's /ws endpoint with the given username and room.
func connectWS(t *testing.T, srv *httptest.Server, username, room string) *websocket.Conn {
	t.Helper()
	u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?username=" + url.QueryEscape(username) + "&room=" + url.QueryEscape(room)
	conn, _, err := websocket.DefaultDialer.Dial(u, nil)
	if err != nil {
		t.Fatalf("failed to connect as %s: %v", username, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// readMsg reads the next JSON message from conn, failing the test on timeout or error.
func readMsg(t *testing.T, conn *websocket.Conn) models.Message {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var msg models.Message
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("readMsg: %v", err)
	}
	return msg
}

// readUntil reads messages until one with the given type is found (skipping others).
func readUntil(t *testing.T, conn *websocket.Conn, msgType models.MessageType) models.Message {
	t.Helper()
	for i := 0; i < 20; i++ {
		msg := readMsg(t, conn)
		if msg.Type == msgType {
			return msg
		}
	}
	t.Fatalf("did not receive message of type %s within 20 reads", msgType)
	return models.Message{}
}

// TestIntegration_TwoClients_ChatBroadcast verifies that a chat message sent by
// one client is broadcast to all clients in the same room (Requirements 1.1, 4.1).
func TestIntegration_TwoClients_ChatBroadcast(t *testing.T) {
	srv, _ := newTestServer(t, []string{"*"})

	// Connect Alice and drain her join notification.
	clientA := connectWS(t, srv, "Alice", "test")
	readUntil(t, clientA, models.TypeJoin)

	// Connect Bob and drain his initial messages (history + join).
	clientB := connectWS(t, srv, "Bob", "test")
	time.Sleep(50 * time.Millisecond)
	readUntil(t, clientB, models.TypeJoin)

	// Alice also receives Bob's join notification.
	readUntil(t, clientA, models.TypeJoin)

	// Alice sends a chat message.
	err := clientA.WriteJSON(models.Message{Content: "hello"})
	if err != nil {
		t.Fatalf("Alice failed to send message: %v", err)
	}

	// Both Alice and Bob should receive the chat message.
	msgA := readUntil(t, clientA, models.TypeChat)
	msgB := readUntil(t, clientB, models.TypeChat)

	for _, msg := range []models.Message{msgA, msgB} {
		if msg.Type != models.TypeChat {
			t.Errorf("expected type=%s, got %s", models.TypeChat, msg.Type)
		}
		if msg.Username != "Alice" {
			t.Errorf("expected username=Alice, got %s", msg.Username)
		}
		if msg.Content != "hello" {
			t.Errorf("expected content=hello, got %s", msg.Content)
		}
	}
}

// TestIntegration_JoinLeave_Notifications verifies that join and leave events are
// broadcast to existing room members (Requirements 4.2, 5.1).
func TestIntegration_JoinLeave_Notifications(t *testing.T) {
	srv, _ := newTestServer(t, []string{"*"})

	// Connect Alice and drain her own join.
	clientA := connectWS(t, srv, "Alice", "lobby")
	readUntil(t, clientA, models.TypeJoin)

	// Connect Bob — Alice should receive a join notification for Bob.
	clientB := connectWS(t, srv, "Bob", "lobby")
	time.Sleep(50 * time.Millisecond)

	joinMsg := readUntil(t, clientA, models.TypeJoin)
	if joinMsg.Username != "Bob" {
		t.Errorf("expected join from Bob, got %s", joinMsg.Username)
	}

	// Close Bob's connection — Alice should receive a leave notification.
	clientB.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
	time.Sleep(50 * time.Millisecond)

	leaveMsg := readUntil(t, clientA, models.TypeLeave)
	if leaveMsg.Username != "Bob" {
		t.Errorf("expected leave from Bob, got %s", leaveMsg.Username)
	}
}

// TestIntegration_TypingIndicator verifies that typing events are forwarded to
// other room members but NOT echoed back to the sender (Requirements 7.1, 8.1).
func TestIntegration_TypingIndicator(t *testing.T) {
	srv, _ := newTestServer(t, []string{"*"})

	clientA := connectWS(t, srv, "Alice", "typing-room")
	readUntil(t, clientA, models.TypeJoin)

	clientB := connectWS(t, srv, "Bob", "typing-room")
	time.Sleep(50 * time.Millisecond)
	// Drain Bob's join messages.
	readUntil(t, clientB, models.TypeJoin)
	// Drain Alice's notification of Bob joining.
	readUntil(t, clientA, models.TypeJoin)

	// Alice sends a typing indicator.
	err := clientA.WriteJSON(models.Message{Type: models.TypeTyping})
	if err != nil {
		t.Fatalf("Alice failed to send typing: %v", err)
	}

	// Bob should receive the typing indicator with Alice's username.
	typingMsg := readUntil(t, clientB, models.TypeTyping)
	if typingMsg.Username != "Alice" {
		t.Errorf("expected typing from Alice, got %s", typingMsg.Username)
	}

	// Alice should NOT receive her own typing indicator.
	clientA.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	var msg models.Message
	err = clientA.ReadJSON(&msg)
	if err == nil {
		// Only fail if we actually got a typing message back to Alice.
		if msg.Type == models.TypeTyping {
			t.Error("Alice should not receive her own typing indicator")
		}
	}
	// A timeout error here is the expected (correct) outcome.
}

// TestIntegration_PrivateMessage verifies that private messages are delivered only
// to the sender and recipient, not to other room members (Requirements 6.1, 2.2).
func TestIntegration_PrivateMessage(t *testing.T) {
	srv, _ := newTestServer(t, []string{"*"})

	clientA := connectWS(t, srv, "Alice", "private-room")
	readUntil(t, clientA, models.TypeJoin)

	clientB := connectWS(t, srv, "Bob", "private-room")
	time.Sleep(50 * time.Millisecond)
	readUntil(t, clientB, models.TypeJoin)
	readUntil(t, clientA, models.TypeJoin) // Bob's join notification to Alice

	clientC := connectWS(t, srv, "Charlie", "private-room")
	time.Sleep(50 * time.Millisecond)
	readUntil(t, clientC, models.TypeJoin)
	readUntil(t, clientA, models.TypeJoin) // Charlie's join to Alice
	readUntil(t, clientB, models.TypeJoin) // Charlie's join to Bob

	// Alice sends a private message to Bob.
	err := clientA.WriteJSON(models.Message{
		Type:    models.TypePrivate,
		To:      "Bob",
		Content: "secret",
	})
	if err != nil {
		t.Fatalf("Alice failed to send private message: %v", err)
	}

	// Bob should receive the private message.
	msgB := readUntil(t, clientB, models.TypePrivate)
	if msgB.Content != "secret" {
		t.Errorf("Bob expected content=secret, got %s", msgB.Content)
	}

	// Alice should receive an echo of the private message.
	msgA := readUntil(t, clientA, models.TypePrivate)
	if msgA.Content != "secret" {
		t.Errorf("Alice echo expected content=secret, got %s", msgA.Content)
	}

	// Charlie should NOT receive the private message.
	clientC.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	var msg models.Message
	err = clientC.ReadJSON(&msg)
	if err == nil && msg.Type == models.TypePrivate {
		t.Error("Charlie should not receive a private message between Alice and Bob")
	}
}

// TestIntegration_History_OnJoin verifies that a newly connected client receives
// the room's message history before the join broadcast (Requirements 15.2).
func TestIntegration_History_OnJoin(t *testing.T) {
	srv, _ := newTestServer(t, []string{"*"})

	// Connect Alice and drain her join.
	clientA := connectWS(t, srv, "Alice", "history-room")
	readUntil(t, clientA, models.TypeJoin)

	// Alice sends 3 chat messages.
	for i := 0; i < 3; i++ {
		err := clientA.WriteJSON(models.Message{Content: "msg"})
		if err != nil {
			t.Fatalf("Alice failed to send message %d: %v", i, err)
		}
		// Drain Alice's own broadcast echo so the messages are processed.
		readUntil(t, clientA, models.TypeChat)
	}

	// Connect Bob — he should receive 3 history messages before the join broadcast.
	clientB := connectWS(t, srv, "Bob", "history-room")
	time.Sleep(50 * time.Millisecond)

	historyCount := 0
	for i := 0; i < 10; i++ {
		clientB.SetReadDeadline(time.Now().Add(3 * time.Second))
		var msg models.Message
		if err := clientB.ReadJSON(&msg); err != nil {
			break
		}
		if msg.Type == models.TypeHistory {
			historyCount++
		}
		if msg.Type == models.TypeJoin {
			// Join broadcast signals end of history delivery.
			break
		}
	}

	if historyCount != 3 {
		t.Errorf("expected 3 history messages, got %d", historyCount)
	}
}

// TestIntegration_OriginValidator_Rejects verifies that connections from
// disallowed origins are rejected with HTTP 403 (Requirements 4.1).
func TestIntegration_OriginValidator_Rejects(t *testing.T) {
	srv, _ := newTestServer(t, []string{"http://allowed.example.com"})

	u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?username=Hacker&room=test"

	header := http.Header{}
	header.Set("Origin", "http://evil.example.com")

	_, resp, err := websocket.DefaultDialer.Dial(u, header)
	if err == nil {
		t.Fatal("expected connection to be rejected, but it succeeded")
	}
	if resp == nil {
		t.Fatal("expected an HTTP response with status 403, got nil")
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("expected status 403, got %d", resp.StatusCode)
	}
}

func TestIntegration_OriginValidator_DefaultsToWildcardWhenEnvMissing(t *testing.T) {
	os.Unsetenv("ALLOWED_ORIGINS")

	msgStore := store.NewInMemoryStore(500)
	h := hub.NewHub(msgStore)
	go h.Run()

	chatHandler := handlers.NewChatHandler(h)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", chatHandler.ServeWS)

	srv := httptest.NewServer(mux)
	t.Cleanup(func() { srv.Close() })

	u := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?username=User&room=test"
	header := http.Header{}
	header.Set("Origin", "http://any.example.com")

	conn, _, err := websocket.DefaultDialer.Dial(u, header)
	if err != nil {
		t.Fatalf("expected connection to succeed when ALLOWED_ORIGINS unset, got %v", err)
	}
	conn.Close()
}
