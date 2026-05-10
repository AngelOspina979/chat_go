package hub

import (
	"context"
	"log"

	"chat-app/internal/models"
	"chat-app/internal/store"
)

// Hub es el corazón del chat: gestiona clientes y distribuye mensajes
// Todo pasa por canales — esto es Go concurrente en acción
type Hub struct {
	// Clientes activos agrupados por sala: map[sala]map[cliente]bool
	Rooms map[string]map[*Client]bool

	// Canales de comunicación (la magia de Go)
	Register   chan *Client        // cliente nuevo se conecta
	Unregister chan *Client        // cliente se desconecta
	Broadcast  chan models.Message // mensaje para distribuir
	Private    chan models.Message // mensaje privado entre usuarios

	store store.MessageStore // persistencia de mensajes
}

// NewHub crea e inicializa el hub
func NewHub(s store.MessageStore) *Hub {
	return &Hub{
		Rooms:      make(map[string]map[*Client]bool),
		Register:   make(chan *Client),
		Unregister: make(chan *Client),
		Broadcast:  make(chan models.Message, 256),
		Private:    make(chan models.Message, 256),
		store:      s,
	}
}

// Run es el loop principal del hub — corre en una goroutine dedicada
// Procesa eventos de forma secuencial y segura (sin mutex necesario)
func (h *Hub) Run() {
	for {
		select {

		// ── Nuevo cliente ────────────────────────────────────────────
		case client := <-h.Register:
			// Crear la sala si no existe
			if _, ok := h.Rooms[client.Room]; !ok {
				h.Rooms[client.Room] = make(map[*Client]bool)
			}
			h.Rooms[client.Room][client] = true

			// Entregar historial antes del broadcast de join
			if msgs, err := h.store.LoadHistory(context.Background(), client.Room, 50); err == nil {
				for _, m := range msgs {
					m.Type = models.TypeHistory
					client.Send <- m
				}
			}

			log.Printf("✅ [%s] %s se conectó (%d en sala)",
				client.Room, client.Username, len(h.Rooms[client.Room]))

			// Notificar a todos que alguien llegó
			h.broadcastToRoom(client.Room, models.Message{
				Type:     models.TypeJoin,
				Username: client.Username,
				Content:  client.Username + " se unió al chat 👋",
				Room:     client.Room,
				Users:    h.usersInRoom(client.Room),
			})

		// ── Cliente se desconecta ─────────────────────────────────────
		case client := <-h.Unregister:
			if room, ok := h.Rooms[client.Room]; ok {
				if _, ok := room[client]; ok {
					delete(room, client)
					close(client.Send)

					log.Printf("❌ [%s] %s se desconectó (%d en sala)",
						client.Room, client.Username, len(h.Rooms[client.Room]))

					// Notificar a todos que alguien salió
					if len(room) > 0 {
						h.broadcastToRoom(client.Room, models.Message{
							Type:     models.TypeLeave,
							Username: client.Username,
							Content:  client.Username + " salió del chat",
							Room:     client.Room,
							Users:    h.usersInRoom(client.Room),
						})
					}
					// Limpiar sala vacía
					if len(room) == 0 {
						delete(h.Rooms, client.Room)
					}
				}
			}

		// ── Mensaje para distribuir ───────────────────────────────────
		case msg := <-h.Broadcast:
			switch msg.Type {
			case models.TypeChat:
				// Persistir antes de distribuir
				if err := h.store.Save(context.Background(), msg); err != nil {
					// Notificar al remitente del error; no distribuir
					if sender := h.findClientByUsername(msg.Room, msg.Username); sender != nil {
						sender.Send <- models.Message{
							Type:    models.TypeError,
							Content: "failed to save message: " + err.Error(),
							Room:    msg.Room,
						}
					}
				} else {
					h.broadcastToRoom(msg.Room, msg)
				}
			case models.TypeTyping:
				// Distribuir a todos excepto el remitente; no persistir
				senderClient := h.findClientByUsername(msg.Room, msg.Username)
				h.broadcastToRoomExcept(msg.Room, msg, senderClient)
			default:
				h.broadcastToRoom(msg.Room, msg)
			}

		// ── Mensaje privado ───────────────────────────────────────────
		case msg := <-h.Private:
			// Persistir el mensaje privado
			h.store.Save(context.Background(), msg) //nolint:errcheck

			recipient := h.findClientByUsername(msg.Room, msg.To)
			sender := h.findClientByUsername(msg.Room, msg.Username)

			// Descartar si el destinatario no existe o es el mismo remitente
			if recipient == nil || msg.To == msg.Username {
				continue
			}

			recipient.Send <- msg
			if sender != nil {
				sender.Send <- msg
			}
		}
	}
}

// broadcastToRoom envía un mensaje a todos los clientes de una sala
func (h *Hub) broadcastToRoom(room string, msg models.Message) {
	clients, ok := h.Rooms[room]
	if !ok {
		return
	}
	for client := range clients {
		select {
		case client.Send <- msg:
		default:
			// Si el canal está lleno, desconectar al cliente
			close(client.Send)
			delete(clients, client)
		}
	}
}

// broadcastToRoomExcept sends a message to all clients in a room except the excluded one
func (h *Hub) broadcastToRoomExcept(room string, msg models.Message, exclude *Client) {
	clients, ok := h.Rooms[room]
	if !ok {
		return
	}
	for client := range clients {
		if client == exclude {
			continue
		}
		select {
		case client.Send <- msg:
		default:
			close(client.Send)
			delete(clients, client)
		}
	}
}

// usersInRoom retorna los nombres de todos en una sala
func (h *Hub) usersInRoom(room string) []string {
	var users []string
	for client := range h.Rooms[room] {
		users = append(users, client.Username)
	}
	return users
}
