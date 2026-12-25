package unsubscribe

import "time"

// Closed says whether an address that left a stream at at is still closed to a
// send whose category its person last turned on themselves at turnedOnAt (zero:
// never, not known, or an address without an account). The later of the two is
// their last word. Every send of the stream decides by it; a bounce is another
// record and is not asked here.
func Closed(at, turnedOnAt time.Time) bool { return !turnedOnAt.After(at) }
