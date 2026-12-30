//go:build race

package pillar

import "time"

const highTPSBuildBudget = 5 * time.Second
