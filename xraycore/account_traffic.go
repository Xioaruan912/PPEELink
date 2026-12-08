package xraycore

import "strconv"

const AccountTrafficBatchVersion = 1

// AccountTrafficBatch is immutable once sent. A stream survives normal restarts,
// and the agent never sends a newer sequence until the previous one is acknowledged.
type AccountTrafficBatch struct {
	StreamID string             `json:"streamId"`
	Sequence int64              `json:"sequence"`
	Counters map[string]Counter `json:"counters"`
}

func (b AccountTrafficBatch) ID() string {
	return b.StreamID + ":" + strconv.FormatInt(b.Sequence, 10)
}
