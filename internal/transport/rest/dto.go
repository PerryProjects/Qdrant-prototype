package rest

import (
	"time"

	"github.com/perryprojects/qdrant-prototype/internal/auth"
	"github.com/perryprojects/qdrant-prototype/internal/domain"
	"github.com/perryprojects/qdrant-prototype/internal/service"
)

// UserInfo describes the signed-in account.
//
// swagger:model UserInfo
type UserInfo struct {
	// example: 9681fef1-65c8-4617-b987-e45b062ca3dc
	ID string `json:"id"`
	// example: admin@example.com
	Email string `json:"email"`
	// enum: user,admin
	Role string `json:"role"`
}

func toUserInfo(u domain.User) UserInfo {
	return UserInfo{ID: u.ID.String(), Email: u.Email, Role: string(u.Role)}
}

// LoginRequest are the credentials of a sign-in.
//
// swagger:model LoginRequest
type LoginRequest struct {
	// required: true
	// example: admin@example.com
	Email string `json:"email"`
	// required: true
	Password string `json:"password"`
}

// SessionResponse carries the short-lived access token. The refresh token is never part of the body;
// it is set as an HttpOnly cookie named refresh_token.
//
// swagger:model SessionResponse
type SessionResponse struct {
	// JWT to send as "Authorization: Bearer <token>".
	AccessToken string `json:"access_token"`
	// example: Bearer
	TokenType string `json:"token_type"`
	// Lifetime of the access token in seconds.
	// example: 900
	ExpiresIn int      `json:"expires_in"`
	User      UserInfo `json:"user"`
}

func toSessionResponse(s auth.Session) SessionResponse {
	return SessionResponse{AccessToken: s.AccessToken, TokenType: "Bearer", ExpiresIn: int(s.ExpiresIn.Seconds()), User: toUserInfo(s.User)}
}

// Image is a stored image with its indexing state and a short-lived download URL.
//
// swagger:model Image
type Image struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	// pending until the worker has embedded the image.
	// enum: pending,indexed,failed
	Status string `json:"status"`
	// Failure reason when status is "failed".
	Error     string    `json:"error"`
	CreatedAt time.Time `json:"created_at"`
	// Presigned URL on the object store; valid for a few minutes. Do not send the bearer token to it.
	URL string `json:"url"`
}

func toImage(v service.ImageView) Image {
	return Image{ID: v.ID.String(), Filename: v.Filename, ContentType: v.ContentType, SizeBytes: v.SizeBytes,
		Status: string(v.Status), Error: v.Error, CreatedAt: v.CreatedAt, URL: v.URL}
}

// ImageList is one page of images, newest first.
//
// swagger:model ImageList
type ImageList struct {
	Items []Image `json:"items"`
	// Opaque cursor of the next page; omitted on the last page.
	NextCursor string `json:"next_cursor,omitempty"`
}

// UploadResponse acknowledges an upload. Indexing happens asynchronously.
//
// swagger:model UploadResponse
type UploadResponse struct {
	ID string `json:"id"`
	// example: pending
	Status string `json:"status"`
	// False when the image is stored but the job could not be queued; POST /admin/reindex picks it up.
	Queued bool `json:"queued"`
}

// SearchHit is one search result.
//
// swagger:model SearchHit
type SearchHit struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	// Cosine similarity between the query and the image; higher is better.
	Score float32 `json:"score"`
	URL   string  `json:"url"`
}

// SearchResponse lists the best matches, best first.
//
// swagger:model SearchResponse
type SearchResponse struct {
	Query string `json:"query"`
	// Embedding model that produced the indexed vectors.
	Model   string      `json:"model"`
	Results []SearchHit `json:"results"`
}

func toSearchResponse(r service.SearchResult) SearchResponse {
	out := SearchResponse{Query: r.Query, Model: r.Model, Results: make([]SearchHit, len(r.Hits))}
	for i, h := range r.Hits {
		out.Results[i] = SearchHit{ID: h.ID.String(), Filename: h.Filename, ContentType: h.ContentType, Score: h.Score, URL: h.URL}
	}
	return out
}

// StatsResponse counts images per indexing state.
//
// swagger:model StatsResponse
type StatsResponse struct {
	Pending int `json:"pending"`
	Indexed int `json:"indexed"`
	Failed  int `json:"failed"`
}

// ReindexResponse reports how many indexing jobs were queued.
//
// swagger:model ReindexResponse
type ReindexResponse struct {
	Enqueued int `json:"enqueued"`
	// enum: unindexed,all
	Scope string `json:"scope"`
}
