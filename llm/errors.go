package llm

const (
	ErrorFieldAPIKey              = "api_key"
	MessageAPIKeyMissing          = "%s API key is required (set via config or environment variable)" // #nosec G101 -- error message, not a credential
	MessageMaxRetriesExceeded     = "max retries exceeded"
	MessageBadRequest             = "bad request"
	MessageInvalidAPIKey          = "invalid API key"                    // #nosec G101 -- error message, not a credential
	MessageAPIKeyLacksPermissions = "API key lacks required permissions" // #nosec G101 -- error message, not a credential
	MessageModelNotFound          = "model not found"
)
