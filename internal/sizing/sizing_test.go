package sizing

import (
	"errors"
	"testing"

	"pgregory.net/rapid"
)

func TestKnown(t *testing.T) {
	// 1000 msg/s x 20 ms = 20 busy consumers; at 70% target -> 28.57 -> 29
	n, err := Consumers(1000, 0.02, 0.7)
	if err != nil || n != 29 {
		t.Fatalf("got %d, %v", n, err)
	}
	if n, _ := Consumers(0, 0.02, 0.7); n != 1 {
		t.Errorf("idle topic needs 1 consumer, got %d", n)
	}
}

func TestMinimalAndSufficient(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		rate := rapid.Float64Range(0, 100000).Draw(t, "rate")
		svc := rapid.Float64Range(0.0001, 2).Draw(t, "svc")
		u := rapid.Float64Range(0.1, 1).Draw(t, "util")
		n, err := Consumers(rate, svc, u)
		if err != nil {
			t.Fatal(err)
		}
		load := rate * svc
		if float64(n)*u < load-1e-6 {
			t.Fatalf("%d consumers at %.2f util cannot carry load %.3f", n, u, load)
		}
		if n > 1 && float64(n-1)*u >= load+1e-6 {
			t.Fatalf("%d is not minimal for load %.3f", n, load)
		}
	})
}

func TestInvalid(t *testing.T) {
	for _, c := range [][3]float64{{-1, 1, 0.5}, {1, 0, 0.5}, {1, 1, 0}, {1, 1, 1.5}} {
		if _, err := Consumers(c[0], c[1], c[2]); !errors.Is(err, ErrInvalid) {
			t.Errorf("%v accepted", c)
		}
	}
}

func TestCheckPartitions(t *testing.T) {
	_, fix, err := Check(12, 1000, 0.02, 0.7)
	if err != nil || fix == "" {
		t.Fatalf("12 partitions for 29 consumers should give a fix, got %q %v", fix, err)
	}
	_, fix, _ = Check(32, 1000, 0.02, 0.7)
	if fix != "" {
		t.Errorf("32 partitions is enough, got %q", fix)
	}
}
