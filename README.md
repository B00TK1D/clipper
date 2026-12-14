# clipper

A minimal shared clipboard. Every URL is its own clipboard space, and everyone viewing that URL sees edits live over a WebSocket. Opening the site without a room redirects to a random 8-character one.

Dark mode, no accounts, no database.

## Run

```sh
docker compose up --build
```

Then open <http://localhost:8080>. Use `CLIPPER_PORT=9000 docker compose up --build` to expose a different host port.

Without Docker:

```sh
go run .
```

## How it works

- `GET /` redirects to `/<random8>`.
- `GET /<room>` serves the UI.
- `GET /ws/<room>` is the live channel. Each text message is the full clipboard, kept in memory and broadcast to everyone in the room.
- Rooms live in memory and are cleared when the process restarts. Clips are capped at 1 MiB.
