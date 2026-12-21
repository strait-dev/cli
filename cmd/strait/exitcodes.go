package main

import "github.com/strait-dev/cli/internal/api"

// Exit codes of the CLI. They live in internal/api, which maps every error to
// one (api.ExitCode); these names are kept for the commands and the tests of
// this package.
const (
	// ExitOK is success.
	ExitOK = api.ExitOK
	// ExitGeneralError is an unexpected or unclassified error.
	ExitGeneralError = api.ExitGeneralError
	// ExitPanic is a panic of the CLI.
	ExitPanic = api.ExitPanic
	// ExitConfigError is a configuration or usage error.
	ExitConfigError = api.ExitConfigError
	// ExitAuthError is a missing or invalid key, or a missing permission.
	ExitAuthError = api.ExitAuthError
	// ExitNotFound is a resource that does not exist.
	ExitNotFound = api.ExitNotFound
	// ExitConflict is an operation that conflicts with the state of the resource.
	ExitConflict = api.ExitConflict
	// ExitValidation is a request refused as invalid.
	ExitValidation = api.ExitValidation
	// ExitServerError is a server that failed or cannot be reached.
	ExitServerError = api.ExitServerError
)
