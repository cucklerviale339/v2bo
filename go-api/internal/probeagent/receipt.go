package probeagent

import (
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// One receipt per decoded task list. Heartbeat headers are optional, so older
// panels with strict JSON bodies still accept a new agent. A failed poll never
// refreshes the counters and a successful empty poll explicitly reports zero.
type taskReceipt struct {
	at    time.Time
	value string
}

func (a *Agent) acknowledgeTasks(tasks []Task) {
	seen := make(map[int64]bool, len(tasks))
	var entries, ports, pool, runs int
	for _, task := range tasks {
		if seen[task.TargetID] || task.TargetID == 0 || a.auxiliary != (task.TargetID < 0) {
			continue
		}
		seen[task.TargetID] = true
		if !a.auxiliary {
			continue
		}
		switch task.Kind {
		case "entry":
			entries++
		case "port":
			ports++
		case "pool":
			pool++
		case "run":
			runs++
		default:
			return // old panel without task kinds
		}
	}
	if !a.auxiliary {
		a.dnsReceipt.Store(&taskReceipt{time.Now(), strconv.Itoa(len(seen))})
	} else if a.auxiliaryParent != nil {
		a.auxiliaryParent.monitorReceipt.Store(&taskReceipt{time.Now(), fmt.Sprintf("%d,%d,%d,%d", entries, ports, pool, runs)})
	}
}

func (a *Agent) addTaskReceipts(req *http.Request) {
	add := func(name string, r *taskReceipt) {
		if r != nil && time.Since(r.at) <= 2*a.cfg.Interval+time.Second {
			req.Header.Set(name, r.value)
		}
	}
	add("X-Forest-DNS-Tasks", a.dnsReceipt.Swap(nil))
	add("X-Forest-Monitor-Tasks", a.monitorReceipt.Swap(nil))
}
