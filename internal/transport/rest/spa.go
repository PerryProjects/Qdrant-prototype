package rest

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/labstack/echo/v5"
)

const assetsDir = "assets/"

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
		if s.isFile(name) {
			c.Response().Header().Set("Cache-Control", fileCacheControl(name))
			return c.FileFS(name, s.deps.Frontend)
		}
		if path.Ext(name) != "" && strings.HasPrefix(name, assetsDir) {
			return echo.ErrNotFound // a missing hashed asset must not turn into index.html
		}
		if !s.isFile("index.html") {
			return notBuilt()
		}
		c.Response().Header().Set("Cache-Control", "no-cache")
		return c.FileFS("index.html", s.deps.Frontend)
	}
}

// isFile reports whether name is a regular file of the embedded frontend.
func (s *Server) isFile(name string) bool {
	if name == "" {
		return false
	}
	st, err := fs.Stat(s.deps.Frontend, name)
	return err == nil && !st.IsDir()
}

func fileCacheControl(name string) string {
	if strings.HasPrefix(name, assetsDir) {
		return "public, max-age=31536000, immutable" // content-hashed file names
	}
	return "no-cache"
}

func notBuilt() error {
	return echo.NewHTTPError(http.StatusNotFound, "frontend not built (run `npm run build` in web/)")
}
