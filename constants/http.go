package constants

// HTTP methods.
const (
	MethodGet    = "GET"
	MethodPost   = "POST"
	MethodPut    = "PUT"
	MethodDelete = "DELETE"
	MethodPatch  = "PATCH"
)

// HTTP content types.
const (
	ContentTypeJSON        = "application/json"
	ContentTypeOctetStream = "application/octet-stream"
)

// HTTP header names.
const (
	HeaderContentType   = "Content-Type"
	HeaderAuthorization = "Authorization"
	HeaderUserAgent     = "User-Agent"
)

// HTTP authentication schemes.
const (
	Bearer = "Bearer"
)

// A2AActionByGet is the action name for querying a task.
const (
	HTTPSScheme = "https"
	HTTPScheme  = "http"
)

// getProtByScheme returns the default port for a given scheme, or "80" if the scheme is unrecognized.
const (
	HTTPSSchemePort = "443"
	HTTPSchemePort  = "80"
)
