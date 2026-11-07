package metrics

const (
	namespace = "canary"

	ReasonRenewRejected = "renew_rejected"
	ReasonRenewError    = "renew_error"

	OpAcquire = "acquire"
	OpRenew   = "renew"
	OpRelease = "release"
)
