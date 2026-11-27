package rest

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"

	"github.com/labstack/echo/v5"
)

// jsonV2 plugs encoding/json/v2 into Echo. Compared to v1 it encodes nil slices as [] (not null),
// and for requests it rejects unknown members and duplicate keys, which catches client typos early.
type jsonV2 struct{}

func (jsonV2) Serialize(c *echo.Context, target any, indent string) error {
	if indent != "" {
		return json.MarshalWrite(c.Response(), target, jsontext.WithIndent(indent))
	}
	return json.MarshalWrite(c.Response(), target)
}

func (jsonV2) Deserialize(c *echo.Context, target any) error {
	err := json.UnmarshalRead(c.Request().Body, target, json.RejectUnknownMembers(true))
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return err // mapped to 413 by the error handler
	}
	return echo.ErrBadRequest.Wrap(err)
}
