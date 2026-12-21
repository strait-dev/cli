package app

import "errors"

// ErrDetachUnsupported means the platform cannot keep a script running after this process exits.
var ErrDetachUnsupported = errors.New("running a script in the background is not supported on this platform")
