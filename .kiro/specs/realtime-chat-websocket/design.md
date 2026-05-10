# Documento de Diseño: realtime-chat-websocket

## Descripción General

GoChat es una aplicación de chat en tiempo real construida sobre Go y el protocolo WebSocket (gorilla/websocket). La arquitectura actual ya implementa el núcleo funcional: upgrade HTTP→WebSocket, un Hub centralizado que gestiona salas y clientes mediante goroutines y canales, y un frontend HTML/JS completo. Este documento describe el diseño para completar e industrializar la aplicación añadiendo persistencia de mensajes, reconexión automática en el cliente, indicador de "escribiendo...", mensajes privados, validación de origen, rate limiting, manejo de errores robusto y cobertura de tests.

El sistema sigue el patrón **Hub-and-Spoke**: un único Hub goroutine serializa todos los eventos de estado (registro, desregistro, broadcast) eliminando la necesidad de mutexes, mientras que cada cliente tiene dos goroutines dedicadas (ReadPump / WritePump) que se comunican con el Hub exclusivamente a través de canales tipados.

---

## Arquitectura

### Vista de componentes

```mermaid
graph TD
    Browser["Browser\n(index.html + JS)"]
    HTTP["net/http\nServeMux"]
    Handler["ChatHandler\n(handlers/ws.go)"]
    Hub["Hub\n(hub/hub.go)"]
    Client["Client\n(hub/client.go)"]
    Store["MessageStore\n(store/store.go)"]
    RateLimiter["RateLimiter\n(middleware/ratelimit.go)"]
    OriginCheck["OriginValidator\n(middleware/origin.go)"]

    Browser -- "HTTP GET /ws" --> HTTP
    HTTP --> OriginCheck
    OriginCheck --> Handler
    Handler -- "Register chan" --> Hub
    Handler -- "new(Client)" --> Client
    Client -- "ReadPump / WritePump" --> Hub
    Hub -- "broadcastToRoom" --> Client
    Hub -- "Persist" --> Store
    Client -- "check quota" --> RateLimiter
    Store -- "history on join" --> Hub
```

### Vista de flujo de datos (secuencia principal)

```mermaid
sequenceDiagram
    participant B as Browser
    participant H as HTTP/Handler
    participant Hub as Hub goroutine
    participant C as Client goroutines
    participant S as MessageStore

    B->>H: GET /ws?username=X&room=Y
    H->>H: ValidateOrigin, CheckUsername
    H->>Hub: Register <- client
    Hub->>S: LoadHistory(room, 50)
    S-->>Hub: []Message
    Hub->>C: Send <- historyMessages
    Hub->>C: Send <- joinBroadcast

    loop Mensaje entrante
        B->>C: WS frame (JSON)
        C->>C: ReadPump: decode + validate
        C->>C: RateLimiter.Allow()
        C->>Hub: Broadcast <- msg
        Hub->>S: Save(msg)
        Hub->>C: broadcastToRoom
        C->>B: WS frame (JSON)
    end

    loop Typing indicator
        B->>C: {"type":"typing"}
        C->>Hub: Broadcast <- typingMsg
        Hub->>C: broadcastToRoom (excl. sender)
        C->>B: {"type":"typing","username":"X"}
    end

    loop Mensaje privado
        B->>C: {"type":"private","to":"Y","content":"..."}
        C->>Hub: Private <- privateMsg
        Hub->>C: Send <- msg (solo destinatario)
        Hub->>S: Save(msg, private=true)
    end

    B->>C: WS close frame
    C->>Hub: Unregister <- client
    Hub->>C: broadcastToRoom (leave)
```

### Vista de reconexión automática (cliente JS)

```mermaid
sequenceDiagram
    participant JS as Browser JS
    participant WS as WebSocket
    participant Srv as Servidor Go

    JS->>WS: new WebSocket(url)
    WS-->>JS: onopen
    WS-->>JS: onclose (red caída)
    JS->>JS: scheduleReconnect(attempt=1)
    Note over JS: backoff = min(30s, 2^attempt * 1s)
    JS->>WS: new WebSocket(url)
    WS-->>JS: onopen (reconectado)
    JS->>JS: attempt = 0, resetBackoff
```

---

## Componentes e Interfaces

### Hub

**Propósito**: Goroutine central que serializa todos los eventos de estado del chat. No requiere mutex porque es el único escritor del mapa `Rooms`.

**Interfaz ampliada**:
```go
type Hub struct {
    Rooms      map[string]map[*Client]bool
    Register   chan *Client
    Unregister chan *Client
    Broadcast  chan models.Message
    Private    chan models.Message   // NUEVO: mensajes privados
    store      MessageStore          // NUEVO: persistencia
}
```

**Responsabilidades**:
- Registrar/desregistrar clientes y notificar a la sala
- Distribuir mensajes de broadcast a todos los clientes de una sala
- Enrutar mensajes privados solo al destinatario
- Persistir mensajes de chat y privados en el store
- Enviar historial al cliente recién conectado

### Client

**Propósito**: Representa una conexión WebSocket activa. Dos goroutines por cliente: ReadPump (lectura) y WritePump (escritura).

**Interfaz ampliada**:
```go
type Client struct {
    Hub         *Hub
    Conn        *websocket.Conn
    Send        chan models.Message
    Username    string
    Room        string
    rateLimiter *rate.Limiter  // NUEVO: golang.org/x/time/rate
}
```

**Responsabilidades**:
- ReadPump: leer frames WebSocket, deserializar JSON, aplicar rate limiting, enrutar al Hub
- WritePump: serializar mensajes del canal Send y escribir al WebSocket, enviar pings periódicos
- Manejar errores de red distinguiendo cierre normal vs. error inesperado

### MessageStore

**Propósito**: Abstracción de persistencia de mensajes. Permite intercambiar la implementación (in-memory, SQLite, PostgreSQL) sin cambiar el Hub.

**Interfaz**:
```go
type MessageStore interface {
    Save(ctx context.Context, msg models.Message) error
    LoadHistory(ctx context.Context, room string, limit int) ([]models.Message, error)
    LoadPrivateHistory(ctx context.Context, userA, userB string, limit int) ([]models.Message, error)
}
```

**Implementaciones previstas**:
- `InMemoryStore`: slice protegido con `sync.RWMutex`, límite configurable (default 500 msgs/sala)
- `SQLiteStore` (extensión futura): base de datos embebida para persistencia entre reinicios

### RateLimiter (middleware)

**Propósito**: Prevenir spam. Cada cliente tiene su propio `rate.Limiter` de la librería `golang.org/x/time/rate`.

**Parámetros por defecto**:
- Rate: 5 mensajes/segundo
- Burst: 10 mensajes

### OriginValidator (middleware)

**Propósito**: Validar el origen HTTP en el upgrade WebSocket para producción.

```go
func NewOriginValidator(allowedOrigins []string) func(r *http.Request) bool
```

---

## Modelos de Datos

### Message (ampliado)

```go
type MessageType string

const (
    TypeChat    MessageType = "chat"
    TypeJoin    MessageType = "join"
    TypeLeave   MessageType = "leave"
    TypeUsers   MessageType = "users"
    TypeError   MessageType = "error"
    TypeTyping  MessageType = "typing"   // NUEVO
    TypePrivate MessageType = "private"  // NUEVO
    TypeHistory MessageType = "history"  // NUEVO
)

type Message struct {
    Type      MessageType `json:"type"`
    Username  string      `json:"username"`
    Content   string      `json:"content"`
    Room      string      `json:"room"`
    Timestamp time.Time   `json:"timestamp"`
    Users     []string    `json:"users,omitempty"`
    To        string      `json:"to,omitempty"`      // NUEVO: destinatario privado
    Private   bool        `json:"private,omitempty"` // NUEVO: flag mensaje privado
    ID        string      `json:"id,omitempty"`      // NUEVO: UUID para deduplicación
}
```

**Reglas de validación**:
- `Content` no puede estar vacío para TypeChat y TypePrivate
- `Content` máximo 500 caracteres (ya aplicado en frontend, validar también en servidor)
- `To` requerido cuando `Type == TypePrivate`
- `Username` no puede estar vacío ni contener caracteres de control

### InMemoryStore (estructura interna)

```go
type InMemoryStore struct {
    mu       sync.RWMutex
    rooms    map[string][]models.Message  // historial por sala
    privates map[string][]models.Message  // historial privado, key = canonicalKey(a,b)
    maxPerRoom int
}
```

---

## Pseudocódigo Algorítmico

### Algoritmo: Hub.Run() ampliado

```pascal
ALGORITHM Hub.Run()
INPUT: canales Register, Unregister, Broadcast, Private
OUTPUT: (loop infinito, efectos en Rooms y store)

BEGIN
  LOOP forever DO
    SELECT
      CASE client ← Register:
        IF Rooms[client.Room] = nil THEN
          Rooms[client.Room] ← new map
        END IF
        Rooms[client.Room][client] ← true
        
        history ← store.LoadHistory(client.Room, 50)
        FOR each msg IN history DO
          client.Send ← msg
        END FOR
        
        broadcastToRoom(client.Room, joinMessage(client))

      CASE client ← Unregister:
        IF client IN Rooms[client.Room] THEN
          DELETE Rooms[client.Room][client]
          CLOSE client.Send
          IF len(Rooms[client.Room]) > 0 THEN
            broadcastToRoom(client.Room, leaveMessage(client))
          END IF
          IF len(Rooms[client.Room]) = 0 THEN
            DELETE Rooms[client.Room]
          END IF
        END IF

      CASE msg ← Broadcast:
        IF msg.Type = TypeChat THEN
          store.Save(msg)
        END IF
        IF msg.Type = TypeTyping THEN
          broadcastToRoomExcept(msg.Room, msg, senderOf(msg))
        ELSE
          broadcastToRoom(msg.Room, msg)
        END IF

      CASE msg ← Private:
        store.Save(msg)
        recipient ← findClientByUsername(msg.Room, msg.To)
        IF recipient ≠ nil THEN
          recipient.Send ← msg
        END IF
        sender ← findClientByUsername(msg.Room, msg.Username)
        IF sender ≠ nil THEN
          sender.Send ← msg  // eco al remitente
        END IF
    END SELECT
  END LOOP
END
```

**Precondiciones**:
- El Hub fue inicializado con `NewHub()` y `store` no es nil
- Todos los canales están inicializados

**Postcondiciones**:
- Cada mensaje de chat queda persistido antes de ser distribuido
- El historial se entrega al cliente antes del mensaje de join
- Los mensajes de typing no se persisten ni se envían al remitente

**Invariante de loop**:
- `Rooms` solo es modificado dentro de este loop (sin races)
- Un cliente desregistrado nunca recibe mensajes adicionales

---

### Algoritmo: Client.ReadPump() ampliado

```pascal
ALGORITHM Client.ReadPump()
INPUT: conexión WebSocket, Hub, RateLimiter
OUTPUT: mensajes enviados al Hub; desregistro al terminar

BEGIN
  DEFER Hub.Unregister ← client
  DEFER conn.Close()

  conn.SetReadLimit(512)
  conn.SetReadDeadline(now + 60s)
  conn.SetPongHandler(λ: conn.SetReadDeadline(now + 60s))

  LOOP forever DO
    _, rawMsg, err ← conn.ReadMessage()
    
    IF err ≠ nil THEN
      IF isNormalClose(err) THEN
        log("cierre normal: " + client.Username)
      ELSE
        log("error inesperado: " + err)
      END IF
      BREAK
    END IF

    msg ← JSON.Unmarshal(rawMsg)
    IF unmarshal failed THEN
      CONTINUE  // ignorar frame malformado
    END IF

    // Validar contenido
    IF msg.Content = "" AND msg.Type IN [TypeChat, TypePrivate] THEN
      CONTINUE
    END IF
    IF len(msg.Content) > 500 THEN
      CONTINUE
    END IF

    // Rate limiting
    IF NOT rateLimiter.Allow() THEN
      client.Send ← errorMessage("Demasiados mensajes, espera un momento")
      CONTINUE
    END IF

    // Completar campos del servidor
    msg.Username  ← client.Username
    msg.Room      ← client.Room
    msg.Timestamp ← now()
    msg.ID        ← newUUID()

    IF msg.Type = TypePrivate THEN
      Hub.Private ← msg
    ELSE IF msg.Type = TypeTyping THEN
      msg.Type ← TypeTyping
      Hub.Broadcast ← msg
    ELSE
      msg.Type ← TypeChat
      Hub.Broadcast ← msg
    END IF
  END LOOP
END
```

**Precondiciones**:
- `conn` es una conexión WebSocket válida y abierta
- `rateLimiter` fue inicializado con los parámetros de cuota

**Postcondiciones**:
- Al salir del loop, `Unregister` siempre se ejecuta (via defer)
- Mensajes malformados o que exceden cuota no llegan al Hub

**Invariante de loop**:
- `msg.Username` y `msg.Room` siempre son los del servidor, nunca del cliente

---

### Algoritmo: InMemoryStore.Save()

```pascal
ALGORITHM InMemoryStore.Save(msg)
INPUT: msg de tipo Message
OUTPUT: error o nil

BEGIN
  mu.Lock()
  DEFER mu.Unlock()

  IF msg.Private THEN
    key ← canonicalKey(msg.Username, msg.To)
    privates[key] ← append(privates[key], msg)
  ELSE
    rooms[msg.Room] ← append(rooms[msg.Room], msg)
    IF len(rooms[msg.Room]) > maxPerRoom THEN
      rooms[msg.Room] ← rooms[msg.Room][len - maxPerRoom : len]
    END IF
  END IF

  RETURN nil
END
```

**Precondiciones**:
- `msg.Room` no está vacío para mensajes no privados
- `msg.Username` y `msg.To` no están vacíos para mensajes privados

**Postcondiciones**:
- El slice de mensajes nunca supera `maxPerRoom` entradas
- `canonicalKey(a,b) = canonicalKey(b,a)` (orden lexicográfico)

---

### Algoritmo: Reconexión automática (JavaScript)

```pascal
ALGORITHM autoReconnect(url, maxAttempts=10)
INPUT: url WebSocket, maxAttempts
OUTPUT: conexión WebSocket activa o abandono

BEGIN
  attempt ← 0

  PROCEDURE connect()
    ws ← new WebSocket(url)
    
    ws.onopen ← λ:
      attempt ← 0
      setStatus(connected)
      showSystemMessage("Reconectado ✓")
    
    ws.onclose ← λ(event):
      setStatus(disconnected)
      IF event.code = 1000 THEN  // cierre limpio intencional
        RETURN  // no reconectar
      END IF
      IF attempt < maxAttempts THEN
        backoff ← min(30000, 1000 * 2^attempt)
        jitter  ← random(0, 1000)
        attempt ← attempt + 1
        showSystemMessage("Reconectando en " + (backoff/1000) + "s...")
        setTimeout(connect, backoff + jitter)
      ELSE
        showSystemMessage("No se pudo reconectar. Recarga la página.")
      END IF
    
    ws.onerror ← λ: log(error)  // onclose se dispara después
  END PROCEDURE

  connect()
END
```

**Precondiciones**:
- `url` es una URL WebSocket válida (ws:// o wss://)
- El servidor está disponible o volverá a estarlo

**Postcondiciones**:
- El backoff exponencial con jitter evita thundering herd
- Un cierre con código 1000 (intencional, botón "Salir") no dispara reconexión

---

## Funciones Clave con Especificaciones Formales

### `NewHub(store MessageStore) *Hub`

```go
func NewHub(store MessageStore) *Hub
```

**Precondiciones**: `store != nil`  
**Postcondiciones**: Retorna Hub con todos los canales inicializados y `hub.store = store`

---

### `Hub.broadcastToRoomExcept(room string, msg Message, exclude *Client)`

```go
func (h *Hub) broadcastToRoomExcept(room string, msg models.Message, exclude *Client)
```

**Precondiciones**: `room` existe en `h.Rooms`  
**Postcondiciones**: El mensaje llega a todos los clientes de la sala excepto `exclude`. Si el canal de un cliente está lleno, ese cliente es desconectado.

---

### `Hub.findClientByUsername(room, username string) *Client`

```go
func (h *Hub) findClientByUsername(room, username string) *Client
```

**Precondiciones**: Llamado solo desde el loop de `Run()` (sin races)  
**Postcondiciones**: Retorna el primer cliente con ese username en la sala, o `nil` si no existe

---

### `NewOriginValidator(allowedOrigins []string) func(*http.Request) bool`

```go
func NewOriginValidator(allowedOrigins []string) func(r *http.Request) bool
```

**Precondiciones**: `allowedOrigins` no está vacío  
**Postcondiciones**: Retorna función que devuelve `true` solo si el header `Origin` de la request está en la lista permitida. Si `allowedOrigins` contiene `"*"`, permite todos (modo desarrollo).

---

### `canonicalKey(a, b string) string`

```go
func canonicalKey(a, b string) string
```

**Precondiciones**: `a != ""`, `b != ""`  
**Postcondiciones**: `canonicalKey(a,b) == canonicalKey(b,a)` — garantiza que el historial privado entre dos usuarios usa siempre la misma clave independientemente del orden.

---

## Ejemplo de Uso

### Conectar con historial

```go
// En ServeWS — después del upgrade
client := &hub.Client{
    Hub:         h.Hub,
    Conn:        conn,
    Send:        make(chan models.Message, 256),
    Username:    username,
    Room:        room,
    rateLimiter: rate.NewLimiter(rate.Limit(5), 10),
}
h.Hub.Register <- client
go client.WritePump()
go client.ReadPump()
// El Hub enviará el historial antes del mensaje de join
```

### Enviar mensaje privado desde el frontend

```javascript
// JS: enviar mensaje privado
ws.send(JSON.stringify({
    type: "private",
    to: "OtroUsuario",
    content: "Hola en privado"
}));

// JS: recibir mensaje privado
case 'private':
    addPrivateMessage(msg); // burbuja con estilo diferente
    break;
```

### Typing indicator

```javascript
// JS: emitir evento typing al escribir
msgInput.addEventListener('input', () => {
    if (ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify({ type: "typing" }));
    }
});

// JS: mostrar indicador al recibirlo
case 'typing':
    showTypingIndicator(msg.username);
    // auto-ocultar tras 2s sin nuevo evento
    break;
```

---

## Manejo de Errores

### Cierre normal vs. error de red (ReadPump)

**Condición**: `conn.ReadMessage()` retorna error  
**Respuesta**: Distinguir con `websocket.IsCloseError(err, 1000, 1001)` para cierre limpio vs. error inesperado  
**Recuperación**: En ambos casos ejecutar `Unregister` via defer; solo loguear el error inesperado

### Canal Send lleno (broadcastToRoom)

**Condición**: `client.Send` está lleno (cliente lento)  
**Respuesta**: Cerrar el canal y eliminar al cliente del mapa  
**Recuperación**: El cliente recibirá un cierre WebSocket y el frontend disparará reconexión automática

### Rate limit excedido

**Condición**: `rateLimiter.Allow()` retorna `false`  
**Respuesta**: Enviar `TypeError` al cliente con mensaje descriptivo; no desconectar  
**Recuperación**: El cliente puede seguir enviando cuando se recupere la cuota

### Origen no permitido

**Condición**: Header `Origin` no está en la lista de permitidos  
**Respuesta**: `upgrader.Upgrade` retorna 403 Forbidden  
**Recuperación**: El frontend muestra error de conexión

---

## Estrategia de Testing

### Tests unitarios

**Librería**: `testing` estándar de Go + `github.com/gorilla/websocket` para test servers

**Casos clave**:
- `TestHub_RegisterUnregister`: verificar que el mapa Rooms se actualiza correctamente
- `TestHub_BroadcastToRoom`: verificar que todos los clientes de una sala reciben el mensaje
- `TestHub_PrivateMessage`: verificar que solo el destinatario recibe el mensaje privado
- `TestHub_TypingExcludesSender`: verificar que el typing no se envía al remitente
- `TestInMemoryStore_Save`: verificar persistencia y límite de mensajes
- `TestInMemoryStore_LoadHistory`: verificar orden cronológico y límite de resultados
- `TestRateLimiter_Allow`: verificar que se bloquea tras superar la cuota
- `TestOriginValidator`: verificar lista blanca de orígenes

### Tests de propiedades (property-based)

**Librería**: `github.com/leanovate/gopter` (Go) o `pgregory.net/rapid`

**Propiedades**:
- Para cualquier secuencia de N mensajes enviados a una sala, `LoadHistory(room, N)` retorna exactamente esos N mensajes en orden cronológico
- Para cualquier par (userA, userB), `canonicalKey(userA, userB) == canonicalKey(userB, userA)`
- Para cualquier cliente con rate limit R, enviar más de R mensajes en 1 segundo resulta en al menos un rechazo

### Tests de integración

- `TestWebSocket_FullFlow`: levantar servidor de test, conectar dos clientes, verificar broadcast
- `TestWebSocket_Reconnect`: simular cierre de conexión y verificar que el cliente se reconecta

---

## Consideraciones de Rendimiento

- El Hub serializa todos los eventos en una sola goroutine: adecuado para cientos de clientes concurrentes. Para miles de salas simultáneas, considerar sharding del Hub por sala.
- `InMemoryStore` usa `sync.RWMutex` con lecturas concurrentes: las lecturas de historial no bloquean entre sí.
- El canal `Send` de cada cliente tiene buffer de 256 mensajes: evita que un cliente lento bloquee el Hub.
- Los pings cada 54 segundos con deadline de 10 segundos detectan conexiones muertas en menos de 64 segundos.

---

## Consideraciones de Seguridad

- **CheckOrigin**: en producción, `allowedOrigins` debe configurarse via variable de entorno (`ALLOWED_ORIGINS`).
- **Rate limiting**: previene spam y ataques de amplificación. Los parámetros (5 msg/s, burst 10) son configurables.
- **Validación de contenido**: el servidor valida longitud y tipo de mensaje independientemente del frontend.
- **Mensajes privados**: el servidor verifica que el destinatario existe en la misma sala antes de enrutar.
- **XSS**: el frontend ya aplica `escapeHTML()` en todos los contenidos renderizados.
- **TLS**: en producción usar `wss://` con certificado válido; el servidor debe correr detrás de un proxy TLS (nginx, Caddy) o usar `http.ListenAndServeTLS`.

---

## Dependencias

| Dependencia | Versión | Uso |
|---|---|---|
| `github.com/gorilla/websocket` | v1.5.1 | Protocolo WebSocket |
| `golang.org/x/time/rate` | latest | Rate limiting por cliente |
| `github.com/google/uuid` | v1.4.0 | Generación de IDs de mensaje |
| `pgregory.net/rapid` (opcional) | latest | Property-based testing |

Las dependencias nuevas (`golang.org/x/time`, `github.com/google/uuid`) son de bajo riesgo, mantenidas activamente y sin dependencias transitivas problemáticas.
