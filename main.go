package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"log"
	"math/big"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
)

const (
	roomIDLength   = 8
	maxClipBytes   = 1 << 20
	writeTimeout   = 10 * time.Second
	pingInterval   = 30 * time.Second
	roomIDAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
)

var roomIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

//go:embed web/index.html
var indexHTML []byte

type client struct {
	conn *websocket.Conn
	send chan []byte
}

type roomState struct {
	content string
	clients map[*client]struct{}
}

type hub struct {
	mu    sync.Mutex
	rooms map[string]*roomState
}

func newHub() *hub {
	return &hub{rooms: make(map[string]*roomState)}
}

func (h *hub) join(room string, c *client) string {
	h.mu.Lock()
	defer h.mu.Unlock()

	r := h.rooms[room]
	if r == nil {
		r = &roomState{clients: make(map[*client]struct{})}
		h.rooms[room] = r
	}
	r.clients[c] = struct{}{}
	return r.content
}

func (h *hub) leave(room string, c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()

	r := h.rooms[room]
	if r == nil {
		return
	}
	delete(r.clients, c)
}

func (h *hub) update(room, content string) {
	h.mu.Lock()
	r := h.rooms[room]
	if r == nil || r.content == content {
		h.mu.Unlock()
		return
	}
	r.content = content
	clients := make([]*client, 0, len(r.clients))
	for c := range r.clients {
		clients = append(clients, c)
	}
	h.mu.Unlock()

	msg := []byte(content)
	for _, c := range clients {
		select {
		case c.send <- msg:
		default:
			// A slow client missed an update; the next update resyncs it.
		}
	}
}

func newRoomID() string {
	id := make([]byte, roomIDLength)
	max := big.NewInt(int64(len(roomIDAlphabet)))
	for i := range id {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			log.Fatalf("generate room id: %v", err)
		}
		id[i] = roomIDAlphabet[n.Int64()]
	}
	return string(id)
}

func handleRoot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/"+newRoomID(), http.StatusFound)
}

func handlePage(w http.ResponseWriter, r *http.Request) {
	if !roomIDPattern.MatchString(r.PathValue("room")) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Write(indexHTML)
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (h *hub) handleWS(w http.ResponseWriter, r *http.Request) {
	room := r.PathValue("room")
	if !roomIDPattern.MatchString(room) {
		http.NotFound(w, r)
		return
	}

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		log.Printf("websocket accept: %v", err)
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(maxClipBytes)

	c := &client{conn: conn, send: make(chan []byte, 32)}
	initial := h.join(room, c)
	c.send <- []byte(initial)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer h.leave(room, c)

	go func() {
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case msg := <-c.send:
				wctx, wcancel := context.WithTimeout(ctx, writeTimeout)
				err := conn.Write(wctx, websocket.MessageText, msg)
				wcancel()
				if err != nil {
					cancel()
					return
				}
			case <-ticker.C:
				pctx, pcancel := context.WithTimeout(ctx, writeTimeout)
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()

	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageText {
			h.update(room, string(data))
		}
	}
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	h := newHub()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", handleRoot)
	mux.HandleFunc("GET /{room}", handlePage)
	mux.HandleFunc("GET /ws/{room}", h.handleWS)
	mux.HandleFunc("GET /healthz", handleHealth)

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    1 << 16,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Printf("clipper listening on :%s", port)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
