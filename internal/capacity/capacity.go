// Package capacity compares llama-swap's pool for a GPU with the VRAM its
// models can really get while other apps (LM Studio, games, the desktop)
// hold some of the card.
package capacity

// HeadroomMiB is kept outside llama-swap's pools for the desktop, driver and
// estimator error.
const HeadroomMiB = 1536

// ForModels is the VRAM llama-swap's models can have on a card while other
// apps keep theirs: llama-swap can unload its own models to make room, but it
// can't free another app's memory.
func ForModels(totalMiB, otherMiB int) int {
	return ForModelsWithHeadroom(totalMiB, otherMiB, HeadroomMiB)
}

func ForModelsWithHeadroom(totalMiB, otherMiB, headroomMiB int) int {
	return max(totalMiB-otherMiB-max(headroomMiB, 0), 0)
}

// BlockedByOthers reports whether a model that fits the card (and so its
// default pool) can't load only because of other apps' VRAM.
func BlockedByOthers(needMiB, totalMiB, otherMiB int) bool {
	return needMiB > 0 && needMiB <= totalMiB-HeadroomMiB && needMiB > ForModels(totalMiB, otherMiB)
}

// PoolOverstated reports whether llama-swap could schedule more on a card
// than other apps leave room for. plannedMiB is the sum of the reservations
// of the models placed there; llama-swap never runs more than the pool at
// once, so the plan is capped at it. Small use (the desktop) doesn't count,
// so lanes aren't always amber.
func PoolOverstated(totalMiB, poolMiB, otherMiB, plannedMiB int) bool {
	return PoolOverstatedWithHeadroom(totalMiB, poolMiB, otherMiB, plannedMiB, HeadroomMiB)
}

func PoolOverstatedWithHeadroom(totalMiB, poolMiB, otherMiB, plannedMiB, headroomMiB int) bool {
	return Significant(totalMiB, otherMiB) && min(plannedMiB, poolMiB) > ForModelsWithHeadroom(totalMiB, otherMiB, headroomMiB)
}

// Significant is other apps' use worth warning about: over a tenth of the
// card or over 2 GiB. The desktop alone typically takes a few hundred MiB.
func Significant(totalMiB, otherMiB int) bool {
	return otherMiB > totalMiB/10 || otherMiB > 2*1024
}
