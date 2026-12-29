package builds

import (
	"time"
)

func ts(sec int) time.Time { return time.Unix(int64(sec), 0) }
