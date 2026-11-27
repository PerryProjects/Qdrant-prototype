package rest

// General information of the generated API description (swaggo/swag, `task docs`). The operations are
// annotated at their handlers in handlers.go.
//
//	@title						Image search API
//	@version					1.0.0
//	@description				Upload images, let the ML pipeline index them and find them with a text query (German or English).
//	@description				Errors always use the shape {"error":{"code":"...","message":"..."}} with a matching HTTP status.
//	@description				Sign in with POST /auth/login to get a short-lived JWT access token and send it as
//	@description				"Authorization: Bearer <token>". The refresh token lives in an HttpOnly cookie; POST /auth/refresh
//	@description				exchanges it for a new access token and rotates it.
//	@BasePath					/api/v1
//	@schemes					http https
//
//	@securityDefinitions.apikey	BearerAuth
//	@in							header
//	@name						Authorization
//	@description				Enter "Bearer " followed by the access token.
