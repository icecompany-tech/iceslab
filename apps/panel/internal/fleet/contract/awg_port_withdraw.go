package contract

type portWithdrawalQuery struct {
	portCleanupQuery
	Intent string `json:"intent"`
}
type portWithdrawalReply struct {
	OK     bool   `json:"ok"`
	Digest string `json:"digest"`
}

const portWithdrawalPath = "/v1/awg/ports/withdraw"
