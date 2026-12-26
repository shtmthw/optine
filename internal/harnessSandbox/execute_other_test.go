//go:build !linux

package harnessSandbox

import (
	"context"
	"time"
)

const testInCopy = false

func execute(sb *Sandbox, command string, timeout time.Duration) (string, int) {
	return sb.Exec(context.Background(), command, timeout)
}
