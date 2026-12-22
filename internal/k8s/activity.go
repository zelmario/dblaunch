package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Activity says in a few words what a namespace's pods are doing while a
// deploy waits for them: the images still being pulled, else how many pods
// are ready and why the others wait. A first deploy on a slow link spends
// most of its time pulling images (567 MB for PostgreSQL 17), and the
// progress line should say so instead of only counting time.
func Activity(ctx context.Context, kc, ns string) string {
	pulling := pullingImages(ctx, kc, ns)
	if len(pulling) > 0 {
		return "pulling " + strings.Join(pulling, ", ")
	}
	return podsSummary(ctx, kc, ns)
}

type k8sEvent struct {
	Reason         string `json:"reason"`
	Message        string `json:"message"`
	LastTimestamp  string `json:"lastTimestamp"`
	EventTime      string `json:"eventTime"`
	InvolvedObject struct {
		Name string `json:"name"`
	} `json:"involvedObject"`
}

// pullingImages lists the images with a Pulling event and no later Pulled
// event for the same pod.
func pullingImages(ctx context.Context, kc, ns string) []string {
	out, err := Kubectl(ctx, kc, "-n", ns, "get", "events", "-o", "json")
	if err != nil {
		return nil
	}
	var list struct {
		Items []k8sEvent `json:"items"`
	}
	if json.Unmarshal([]byte(out), &list) != nil {
		return nil
	}
	return openPulls(list.Items)
}

func openPulls(events []k8sEvent) []string {
	when := func(e k8sEvent) string {
		if e.LastTimestamp != "" {
			return e.LastTimestamp
		}
		return e.EventTime
	}
	sort.SliceStable(events, func(i, j int) bool { return when(events[i]) < when(events[j]) })
	open := map[string]string{} // pod|image -> image
	for _, e := range events {
		img := quoted(e.Message)
		if img == "" {
			continue
		}
		key := e.InvolvedObject.Name + "|" + img
		switch e.Reason {
		case "Pulling":
			open[key] = img
		case "Pulled", "Failed", "BackOff", "ErrImagePull":
			delete(open, key)
		}
	}
	seen := map[string]bool{}
	var imgs []string
	for _, img := range open {
		short := img[strings.LastIndex(img, "/")+1:]
		if !seen[short] {
			seen[short] = true
			imgs = append(imgs, short)
		}
	}
	sort.Strings(imgs)
	return imgs
}

// quoted returns the first double-quoted string of an event message.
func quoted(s string) string {
	i := strings.IndexByte(s, '"')
	if i < 0 {
		return ""
	}
	j := strings.IndexByte(s[i+1:], '"')
	if j < 0 {
		return ""
	}
	return s[i+1 : i+1+j]
}

// podsSummary says how many pods are ready and the reasons the others
// wait (ContainerCreating, PodInitializing, ImagePullBackOff...).
func podsSummary(ctx context.Context, kc, ns string) string {
	out, err := Kubectl(ctx, kc, "-n", ns, "get", "pods", "-o", "json")
	if err != nil {
		return ""
	}
	var list struct {
		Items []struct {
			Status struct {
				Phase      string `json:"phase"`
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
				ContainerStatuses []struct {
					State struct {
						Waiting *struct {
							Reason string `json:"reason"`
						} `json:"waiting"`
					} `json:"state"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if json.Unmarshal([]byte(out), &list) != nil || len(list.Items) == 0 {
		return ""
	}
	ready, total := 0, 0
	reasons := map[string]int{}
	for _, p := range list.Items {
		if p.Status.Phase == "Succeeded" {
			continue // finished jobs
		}
		total++
		ok := false
		for _, c := range p.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				ok = true
			}
		}
		if ok {
			ready++
			continue
		}
		reason := p.Status.Phase
		for _, c := range p.Status.ContainerStatuses {
			if c.State.Waiting != nil && c.State.Waiting.Reason != "" {
				reason = c.State.Waiting.Reason
				break
			}
		}
		reasons[reason]++
	}
	s := fmt.Sprintf("%d/%d pods ready", ready, total)
	var rs []string
	for r, n := range reasons {
		rs = append(rs, fmt.Sprintf("%d %s", n, r))
	}
	sort.Strings(rs)
	if len(rs) > 0 {
		s += ", " + strings.Join(rs, ", ")
	}
	return s
}
