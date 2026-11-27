package rest

import (
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/auth"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

type userDTO struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

func toUserDTO(u domain.User) userDTO {
	return userDTO{ID: u.ID.String(), Email: u.Email, Role: string(u.Role)}
}

type sessionDTO struct {
	AccessToken string  `json:"access_token"`
	TokenType   string  `json:"token_type"`
	ExpiresIn   int     `json:"expires_in"`
	User        userDTO `json:"user"`
}

func toSessionDTO(s auth.Session) sessionDTO {
	return sessionDTO{AccessToken: s.AccessToken, TokenType: "Bearer", ExpiresIn: int(s.ExpiresIn.Seconds()), User: toUserDTO(s.User)}
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type imageDTO struct {
	ID          string    `json:"id"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"content_type"`
	SizeBytes   int64     `json:"size_bytes"`
	Status      string    `json:"status"`
	Error       string    `json:"error"`
	CreatedAt   time.Time `json:"created_at"`
	URL         string    `json:"url"`
}

func toImageDTO(v service.ImageView) imageDTO {
	return imageDTO{ID: v.ID.String(), Filename: v.Filename, ContentType: v.ContentType, SizeBytes: v.SizeBytes,
		Status: string(v.Status), Error: v.Error, CreatedAt: v.CreatedAt, URL: v.URL}
}

type imageListDTO struct {
	Items      []imageDTO `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}

type uploadDTO struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Queued bool   `json:"queued"`
}

type hitDTO struct {
	ID          string  `json:"id"`
	Filename    string  `json:"filename"`
	ContentType string  `json:"content_type"`
	Score       float32 `json:"score"`
	URL         string  `json:"url"`
}

type searchDTO struct {
	Query   string   `json:"query"`
	Model   string   `json:"model"`
	Results []hitDTO `json:"results"`
}

func toSearchDTO(r service.SearchResult) searchDTO {
	out := searchDTO{Query: r.Query, Model: r.Model, Results: make([]hitDTO, len(r.Hits))}
	for i, h := range r.Hits {
		out.Results[i] = hitDTO{ID: h.ID.String(), Filename: h.Filename, ContentType: h.ContentType, Score: h.Score, URL: h.URL}
	}
	return out
}

type statsDTO struct {
	Pending int `json:"pending"`
	Indexed int `json:"indexed"`
	Failed  int `json:"failed"`
}

type reindexDTO struct {
	Enqueued int    `json:"enqueued"`
	Scope    string `json:"scope"`
}
