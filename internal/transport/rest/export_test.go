package rest

import "github.com/labstack/echo/v5"

// RegisteredRoutes lists the routes of the underlying router, for the OpenAPI drift test.
func RegisteredRoutes(s *Server) []echo.RouteInfo { return s.echo.Router().Routes() }
