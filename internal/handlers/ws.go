package handlers

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"unicode"

	"chat-app/internal/hub"
	"chat-app/internal/middleware"
	"chat-app/internal/models"

	"github.com/gorilla/websocket"
	"golang.org/x/time/rate"
)

// ChatHandler gestiona las conexiones WebSocket
type ChatHandler struct {
	Hub      *hub.Hub
	upgrader websocket.Upgrader
}

func getAllowedOrigins() []string {
	raw, ok := os.LookupEnv("ALLOWED_ORIGINS")
	if !ok || strings.TrimSpace(raw) == "" {
		log.Println("ALLOWED_ORIGINS no configurado: usando '*' como valor predeterminado. Configura ALLOWED_ORIGINS en producción.")
		return []string{"*"}
	}

	rawOrigins := strings.Split(raw, ",")
	filtered := make([]string, 0, len(rawOrigins))
	for _, o := range rawOrigins {
		o = strings.TrimSpace(o)
		if o != "" {
			filtered = append(filtered, o)
		}
	}

	if len(filtered) == 0 {
		log.Println("ALLOWED_ORIGINS fue proporcionado pero no contiene orígenes válidos; usando '*' como valor predeterminado.")
		return []string{"*"}
	}
	return filtered
}

func NewChatHandler(h *hub.Hub) *ChatHandler {
	allowedOrigins := getAllowedOrigins()

	u := websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin:     middleware.NewOriginValidator(allowedOrigins),
	}

	return &ChatHandler{Hub: h, upgrader: u}
}

// ServeWS maneja el upgrade HTTP → WebSocket
// GET /ws?username=Edwin&room=Go
func (h *ChatHandler) ServeWS(w http.ResponseWriter, r *http.Request) {
	// Leer parámetros de la URL
	username := strings.TrimSpace(r.URL.Query().Get("username"))
	room := strings.TrimSpace(r.URL.Query().Get("room"))

	// Validaciones
	if username == "" {
		http.Error(w, "username requerido", http.StatusBadRequest)
		return
	}

	// Reject username longer than 50 characters
	if len([]rune(username)) > 50 {
		http.Error(w, "username demasiado largo", http.StatusBadRequest)
		return
	}

	// Reject username containing control characters
	for _, ch := range username {
		if unicode.IsControl(ch) {
			http.Error(w, "username inválido", http.StatusBadRequest)
			return
		}
	}

	if room == "" {
		room = "General" // sala por defecto
	}

	// Verificar que el username no esté en uso en esa sala
	if h.Hub.IsUsernameTaken(room, username) {
		http.Error(w, "username ya en uso en esta sala", http.StatusConflict)
		return
	}

	// Hacer el upgrade de HTTP a WebSocket
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("Error al hacer upgrade WebSocket: %v", err)
		return
	}

	// Crear el cliente con rate limiter: 5 msg/s sustained, burst 10
	client := &hub.Client{
		Hub:         h.Hub,
		Conn:        conn,
		Send:        make(chan models.Message, 256),
		Username:    username,
		Room:        room,
		RateLimiter: rate.NewLimiter(rate.Limit(5), 10),
	}

	// Registrar en el hub
	h.Hub.Register <- client

	// Lanzar las goroutines de lectura y escritura
	// Cada cliente tiene 2 goroutines corriendo concurrentemente
	go client.WritePump()
	go client.ReadPump()
}

// RoomsHandler retorna las salas activas como un array JSON
func (h *ChatHandler) RoomsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	rooms := h.Hub.ActiveRooms()
	if rooms == nil {
		rooms = []map[string]interface{}{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(rooms)
}
