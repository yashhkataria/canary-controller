package metrics

const (
	namespace = "canary"

	ReasonRenewRejected = "renew_rejected"
	ReasonRenewError    = "renew_error"

	OpAcquire = "acquire"
	OpRenew   = "renew"
	OpRelease = "release"

	ResultSucceeded  = "succeeded"
	ResultRolledBack = "rolled_back"

	VerdictPass         = "pass"
	VerdictFail         = "fail"
	VerdictInconclusive = "inconclusive"
)

var (
	results     = []string{ResultSucceeded, ResultRolledBack}
	verdicts    = []string{VerdictPass, VerdictFail, VerdictInconclusive}
	lossReasons = []string{ReasonRenewRejected, ReasonRenewError}
	lockOps     = []string{OpAcquire, OpRenew, OpRelease}
)

var rolloutDurationBuckets = []float64{30, 60, 120, 300, 600, 1200, 1800, 3600}
