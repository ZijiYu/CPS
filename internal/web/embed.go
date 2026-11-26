package web

import "embed"

// Files contains only static UI assets. Account state is served by authenticated
// management routes; the publicly navigable resource page contains no secrets.
//
//go:embed index.html app.js style.css
var Files embed.FS
