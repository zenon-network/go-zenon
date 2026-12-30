//go:build !race

package pillar

import "time"

const highTPSBuildBudget = 1500 * time.Millisecond
