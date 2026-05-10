package models

import "time"

// MessageType define el tipo de mensaje
type MessageType string

const (
	TypeChat    MessageType = "chat"    // mensaje normal
	TypeJoin    MessageType = "join"    // usuario entró
	TypeLeave   MessageType = "leave"   // usuario salió
	TypeUsers   MessageType = "users"   // lista de usuarios
	TypeError   MessageType = "error"   // error
	TypeTyping  MessageType = "typing"  // usuario escribiendo
	TypePrivate MessageType = "private" // mensaje privado
	TypeHistory MessageType = "history" // historial de mensajes
)

// Message es la estructura que viaja por WebSocket (JSON)
type Message struct {
	Type      MessageType `json:"type"`
	Username  string      `json:"username"`
	Content   string      `json:"content"`
	Room      string      `json:"room"`
	Timestamp time.Time   `json:"timestamp"`
	Users     []string    `json:"users,omitempty"`
	To        string      `json:"to,omitempty"`
	Private   bool        `json:"private,omitempty"`
	ID        string      `json:"id,omitempty"`
}

// JoinRequest es lo que manda el cliente al conectarse
type JoinRequest struct {
	Username string `json:"username"`
	Room     string `json:"room"`
}
