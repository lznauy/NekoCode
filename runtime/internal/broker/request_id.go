package broker

import (
	"math/big"

	"github.com/google/uuid"
)

// Keep the decimal suffix accepted by chat commands while making a delayed
// response distinguishable from requests created by a replacement runtime.
func newRequestID(prefix string) string {
	id := uuid.New()
	return prefix + new(big.Int).SetBytes(id[:]).String()
}
