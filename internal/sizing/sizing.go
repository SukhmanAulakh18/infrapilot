// Package sizing applies Little's law to size Kafka consumers (spec 4.4).
package sizing

import (
	"errors"
	"fmt"
	"math"
)

var ErrInvalid = errors.New("invalid sizing input")

// Consumers returns ceil(arrivalRate * serviceTime / targetUtilization).
// arrivalRate is messages/second, serviceTimeSec is seconds of work per
// message per consumer, targetUtilization is in (0,1] (e.g. 0.7).
// By Little's law, arrivalRate*serviceTime is the average number of
// consumers busy; dividing by the target utilization leaves headroom.
func Consumers(arrivalRate, serviceTimeSec, targetUtil float64) (int, error) {
	if arrivalRate < 0 || serviceTimeSec <= 0 || targetUtil <= 0 || targetUtil > 1 ||
		math.IsNaN(arrivalRate+serviceTimeSec+targetUtil) || math.IsInf(arrivalRate+serviceTimeSec, 0) {
		return 0, fmt.Errorf("%w: rate=%v service=%v util=%v", ErrInvalid, arrivalRate, serviceTimeSec, targetUtil)
	}
	n := int(math.Ceil(arrivalRate*serviceTimeSec/targetUtil - 1e-9))
	return max(n, 1), nil
}

// Check sanity-tests a partition count: a consumer group cannot use more
// consumers than partitions, so partitions must be >= consumers needed.
// It returns the consumers needed and a human fix when partitions are too few.
func Check(partitions int, arrivalRate, serviceTimeSec, targetUtil float64) (consumers int, fix string, err error) {
	consumers, err = Consumers(arrivalRate, serviceTimeSec, targetUtil)
	if err != nil {
		return 0, "", err
	}
	if partitions < consumers {
		fix = fmt.Sprintf("need %d consumers but only %d partitions; increase partitions to at least %d", consumers, partitions, consumers)
	}
	return consumers, fix, nil
}
