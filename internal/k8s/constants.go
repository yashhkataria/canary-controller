package k8s

import "time"

const (
	requestTimeout   = 10 * time.Second
	userAgent        = "canary-controller"
	fieldManager     = "canary-controller"
	subresourceScale = "scale"
)

const (
	RolloutLabel    = "rollout-id"
	OwnerAnnotation = "canary-controller/owner"
)

const (
	stableSuffix = "-stable"
	canarySuffix = "-canary"
)
