package tasks

import (
	"testing"
	"time"
)

func TestDefaultPoll(t *testing.T) {
	for _, c := range []struct {
		tasks []*task
		want  time.Duration
	}{
		{[]*task{{interval: time.Hour}}, time.Minute},
		{[]*task{{interval: 24 * time.Hour}}, 5 * time.Minute},
		{[]*task{{interval: time.Hour}, {interval: 5 * time.Minute}}, 10 * time.Second},
		{[]*task{{interval: time.Second, local: true}, {interval: 2 * time.Hour}}, 2 * time.Minute},
		{nil, 5 * time.Minute},
	} {
		if got := defaultPoll(c.tasks); got != c.want {
			t.Errorf("defaultPoll(%v) = %v, want %v", c.tasks, got, c.want)
		}
	}
}
