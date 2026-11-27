package rest

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/labstack/echo/v5"
)

// spaHandler serves the built frontend: real files as they are (hashed assets cached for a year),
// every other path falls back to index.html so client-side routes survive a reload. Paths under /api
// never fall back; unknown API routes stay JSON 404s.
func (s *Server) spaHandler() echo.HandlerFunc {
	return func(c *echo.Context) error {
		p := c.Request().URL.Path
		if p == "/api" || strings.HasPrefix(p, "/api/") {
			return echo.ErrNotFound
		}
		if s.deps.Frontend == nil {
			return notBuilt()
		}
		name := strings.TrimPrefix(path.Clean("/"+p), "/")
		if name != "" {
			if st, err := fs.Stat(s.deps.Frontend, name); err == nil && !st.IsDir() {
				if strings.HasPrefix(name, "assets/") {
					c.Response().Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else {
					c.Response().Header().Set("Cache-Control", "no-cache")
				}
				return c.FileFS(name, s.deps.Frontend)
			}
			if path.Ext(name) != "" && strings.HasPrefix(name, "assets/") {
				return echo.ErrNotFound // a missing hashed asset must not turn into index.html
			}
		}
		if _, err := fs.Stat(s.deps.Frontend, "index.html"); err != nil {
			return notBuilt()
		}
		c.Response().Header().Set("Cache-Control", "no-cache")
		return c.FileFS("index.html", s.deps.Frontend)
	}
}

func notBuilt() error {
	return echo.NewHTTPError(http.StatusNotFound, "frontend not built (run `npm run build` in web/)")
}
