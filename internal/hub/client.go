package hub

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"chat-app/internal/models"

	"github.com/gorilla/websocket"
	"golang.org/x/time/rate"
)

// Client representa una conexión WebSocket activa
type Client struct {
	Hub         *Hub
	Conn        *websocket.Conn
	Send        chan models.Message // canal para enviar mensajes a este cliente
	Username    string
	Room        string
	RateLimiter *rate.Limiter
}

// newUUID genera un UUID v4 usando crypto/rand
func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// ReadPump escucha mensajes entrantes del navegador
// Corre en su propia goroutine por cada cliente
func (c *Client) ReadPump() {
	defer func() {
		// Al desconectarse, avisar al hub
		c.Hub.Unregister <- c
		c.Conn.Close()
	}()

	// Límites de seguridad
	c.Conn.SetReadLimit(512)
	c.Conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	c.Conn.SetPongHandler(func(string) error {
		c.Conn.SetReadDeadline(time.Now().Add(60 * time.Second))
		return nil
	})

	for {
		_, rawMsg, err := c.Conn.ReadMessage()
		if err != nil {
			if websocket.IsCloseError(err, 1000, 1001) {
				// Cierre normal — salir sin loguear
				break
			}
			log.Printf("ReadPump error [%s] %s: %v", c.Room, c.Username, err)
			break
		}

		// Deserializar el JSON que mandó el navegador
		var msg models.Message
		if err := json.Unmarshal(rawMsg, &msg); err != nil {
			continue
		}

		// Sobrescribir campos autoritativos del servidor
		msg.Username = c.Username
		msg.Room = c.Room
		msg.Timestamp = time.Now()

		// Validación de contenido para TypeChat y TypePrivate
		if msg.Type == models.TypeChat || msg.Type == models.TypePrivate {
			if strings.TrimSpace(msg.Content) == "" {
				continue
			}
			if len([]rune(msg.Content)) > 500 {
				continue
			}
		}

		// Validación del campo To para TypePrivate
		if msg.Type == models.TypePrivate {
			if strings.TrimSpace(msg.To) == "" {
				continue
			}
		}

		// Rate limiting
		if c.RateLimiter != nil && !c.RateLimiter.Allow() {
			c.Send <- models.Message{
				Type:    models.TypeError,
				Content: "Demasiados mensajes, espera un momento",
				Room:    c.Room,
			}
			continue
		}

		// Asignar UUID al mensaje
		msg.ID = newUUID()

		// Enrutar por tipo
		switch msg.Type {
		case models.TypePrivate:
			c.Hub.Private <- msg
		case models.TypeTyping:
			// Preservar TypeTyping, no sobrescribir el tipo
			c.Hub.Broadcast <- msg
		default:
			msg.Type = models.TypeChat
			c.Hub.Broadcast <- msg
		}
	}
}

// WritePump envía mensajes desde el canal Send al navegador
// Corre en su propia goroutine por cada cliente
func (c *Client) WritePump() {
	ticker := time.NewTicker(54 * time.Second)
	defer func() {
		ticker.Stop()
		c.Conn.Close()
	}()

	for {
		select {
		case msg, ok := <-c.Send:
			c.Conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if !ok {
				// El hub cerró el canal
				c.Conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			// Serializar y enviar como JSON
			if err := c.Conn.WriteJSON(msg); err != nil {
				return
			}

		case <-ticker.C:
			// Ping periódico para mantener la conexión viva
			c.Conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.Conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
