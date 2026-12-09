package sdk

import (
	"errors"

	"github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/placement"
	kvv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/kvv1"
	layoutv1 "github.com/0gfoundation/0g-storage-v2-sdk/0g-storage-common/proto/gen/layoutv1"
)

// RefusalOf is the layout's Refusal of what err reports, if it was refused:
// a REFUSED *AbortError's, or the Refusal detail of a status the instance
// passed on (an upload's or a stream call's), read by placement.RefusalOf.
// Its reason says why; an account refusal's account_reason, resets_at and
// console_url say why the account refused, when it lifts and where its
// owner acts. A REFUSED abort that carried none is a nil Refusal, whose
// getters read UNSPECIFIED.
func RefusalOf(err error) (*layoutv1.Refusal, bool) {
	var a *AbortError
	if errors.As(err, &a) {
		if a.Outcome != kvv1.Outcome_OUTCOME_REFUSED {
			return nil, false
		}
		return a.Refusal, true
	}
	return placement.RefusalOf(err)
}
