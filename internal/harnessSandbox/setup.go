package harnessSandbox

import "errors"

// ErrNeedsSetup is Check's and Enable's answer on Windows until Setup has run.
var ErrNeedsSetup = errors.New("secure mode is not set up on this computer yet, /sandb does that")
