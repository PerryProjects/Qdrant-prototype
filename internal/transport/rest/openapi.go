//lint:file-ignore U1000 the parameter and response types below are only read by go-swagger

// Image search API
//
// Upload images, let the ML pipeline index them and find them with a text query (German or English).
// Errors always use the shape {"error":{"code":"...","message":"..."}} with a matching HTTP status.
//
// Authentication: sign in with POST /auth/login to get a short-lived JWT access token and send it as
// "Authorization: Bearer <token>". The refresh token lives in an HttpOnly cookie; POST /auth/refresh
// exchanges it for a new access token and rotates it.
//
//	Schemes: http, https
//	BasePath: /api/v1
//	Version: 1.0.0
//
//	Consumes:
//	- application/json
//
//	Produces:
//	- application/json
//
//	SecurityDefinitions:
//	  bearer:
//	    type: apiKey
//	    name: Authorization
//	    in: header
//	    description: 'Enter "Bearer " followed by the access token.'
//
// swagger:meta
package rest

import "os"

// This file only carries go-swagger annotations (route, parameter and response descriptions); it adds no
// runtime behavior. Regenerate the spec with `task docs` after changing routes or DTOs. A test fails
// when the committed spec and the registered routes drift apart.

// swagger:route POST /auth/login auth login
//
// Sign in with e-mail and password.
//
// Returns a short-lived access token and sets the refresh token as an HttpOnly, SameSite=Strict cookie
// (refresh_token, path /api/v1/auth). Rate limited per client IP, shared by all replicas.
//
//	Responses:
//	  200: sessionResponse
//	  400: errorResponse
//	  401: errorResponse
//	  429: errorResponse

// swagger:route POST /auth/refresh auth refresh
//
// Exchange the refresh cookie for a new access token.
//
// The refresh token rotates: the response sets a new cookie. Presenting an already rotated token after a
// short grace period ends all sessions of the user. Rate limited like login.
//
//	Responses:
//	  200: sessionResponse
//	  401: errorResponse
//	  429: errorResponse

// swagger:route POST /auth/logout auth logout
//
// End the session.
//
// Revokes the refresh token and clears the cookie. Always succeeds.
//
//	Responses:
//	  204: emptyResponse

// swagger:route GET /auth/me auth me
//
// The signed-in account.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: userResponse
//	  401: errorResponse

// swagger:route POST /images images uploadImage
//
// Upload an image.
//
// Accepts JPEG, PNG, WebP and GIF up to the configured size. The type is detected from the content. The
// image is indexed asynchronously: poll GET /images/{id} until the status is indexed or failed.
//
//	Consumes:
//	- multipart/form-data
//
//	Security:
//	  bearer:
//
//	Responses:
//	  202: uploadResponse
//	  400: errorResponse
//	  401: errorResponse
//	  413: errorResponse
//	  415: errorResponse

// swagger:route GET /images images listImages
//
// List images, newest first.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: imageListResponse
//	  400: errorResponse
//	  401: errorResponse

// swagger:route GET /images/{id} images getImage
//
// Get one image with its indexing state and a download URL.
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: imageResponse
//	  400: errorResponse
//	  401: errorResponse
//	  404: errorResponse

// swagger:route GET /search search search
//
// Find images that match a text (German or English).
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: searchResponse
//	  400: errorResponse
//	  401: errorResponse
//	  503: errorResponse

// swagger:route GET /admin/stats admin adminStats
//
// Number of images per indexing state (admin only).
//
//	Security:
//	  bearer:
//
//	Responses:
//	  200: statsResponse
//	  401: errorResponse
//	  403: errorResponse

// swagger:route POST /admin/reindex admin reindex
//
// Queue indexing jobs (admin only).
//
// Scope "unindexed" queues pending and failed images; "all" queues every image and forces a re-embedding
// (use after changing the embedding model).
//
//	Security:
//	  bearer:
//
//	Responses:
//	  202: reindexResponse
//	  400: errorResponse
//	  401: errorResponse
//	  403: errorResponse
//	  503: errorResponse

// swagger:route GET /openapi.json docs openapi
//
// This API description (OpenAPI 2.0).
//
//	Responses:
//	  200: openapiResponse

// swagger:parameters login
type loginParams struct {
	// in: body
	// required: true
	Body LoginRequest `json:"body"`
}

// swagger:parameters uploadImage
type uploadParams struct {
	// The image file (required).
	//
	// swagger:file
	// in: formData
	File *os.File `json:"file"`
}

// swagger:parameters listImages
type listImagesParams struct {
	// in: query
	// minimum: 1
	// maximum: 100
	// default: 24
	Limit int `json:"limit"`
	// Cursor of the next page from the previous response.
	//
	// in: query
	Cursor string `json:"cursor"`
}

// swagger:parameters getImage
type getImageParams struct {
	// in: path
	// required: true
	ID string `json:"id"`
}

// swagger:parameters search
type searchParams struct {
	// The search text, e.g. "ein Hund am Strand".
	//
	// in: query
	// required: true
	// maxLength: 500
	Q string `json:"q"`
	// in: query
	// minimum: 1
	// maximum: 50
	// default: 24
	Limit int `json:"limit"`
}

// swagger:parameters reindex
type reindexParams struct {
	// in: query
	// enum: unindexed,all
	// default: unindexed
	Scope string `json:"scope"`
}

// swagger:response errorResponse
type errorResponseDoc struct {
	// in: body
	Body ErrorResponse `json:"body"`
}

// swagger:response emptyResponse
type emptyResponseDoc struct{}

// swagger:response sessionResponse
type sessionResponseDoc struct {
	// in: body
	Body SessionResponse `json:"body"`
}

// swagger:response userResponse
type userResponseDoc struct {
	// in: body
	Body UserInfo `json:"body"`
}

// swagger:response uploadResponse
type uploadResponseDoc struct {
	// in: body
	Body UploadResponse `json:"body"`
}

// swagger:response imageListResponse
type imageListResponseDoc struct {
	// in: body
	Body ImageList `json:"body"`
}

// swagger:response imageResponse
type imageResponseDoc struct {
	// in: body
	Body Image `json:"body"`
}

// swagger:response searchResponse
type searchResponseDoc struct {
	// in: body
	Body SearchResponse `json:"body"`
}

// swagger:response statsResponse
type statsResponseDoc struct {
	// in: body
	Body StatsResponse `json:"body"`
}

// swagger:response reindexResponse
type reindexResponseDoc struct {
	// in: body
	Body ReindexResponse `json:"body"`
}

// swagger:response openapiResponse
type openapiResponseDoc struct{}
