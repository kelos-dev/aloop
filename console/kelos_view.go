package console

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
)

type kelosState struct {
	State string
	Count int
}

type kelosView struct {
	Namespace, Error, HistoryError string
	Sessions                       []kelosSession
	Roots                          []*kelosNode
	Selected                       *kelosNode
	Reporting, MetadataUnavailable bool
	Traffic                        kelosTraffic
	States                         []kelosState
	SharedPR                       []*kelosSession
	History                        kelosHistory
	More                           bool
}

var kelosPR = regexp.MustCompile(`^https://github\.com/([a-zA-Z0-9_-]+/[a-zA-Z0-9_.-]+)/pull/([1-9][0-9]*)/?$`)

type kelosPull struct{ Repo, Number, URL, State string }

func (s kelosSession) PR() *kelosPull {
	if s.PullRequest == nil {
		return nil
	}
	m := kelosPR.FindStringSubmatch(s.PullRequest.URL)
	if m == nil || strings.HasSuffix(m[1], "/.") || strings.HasSuffix(m[1], "/..") {
		return nil
	}
	return &kelosPull{m[1], m[2], strings.TrimSuffix(m[0], "/"), s.PullRequest.State}
}

func (k *Kelos) view(ctx context.Context, name string, location *time.Location) *kelosView {
	v := &kelosView{Namespace: k.namespace}
	sessions, err := k.sessions(ctx)
	if err != nil {
		v.Error = "Could not load Sessions. Check the Console connection and refresh."
		return v
	}
	if len(sessions) == 0 {
		return v
	}
	if len(sessions) > 200 {
		sessions = sessions[:200]
		v.More = true
	}
	names := make(map[string]int)
	states := make(map[string]int)
	for i := range sessions {
		s := &sessions[i]
		s.LastActivityAt = s.LastActivityAt.In(location)
		states[s.State()]++
		names[s.DisplayName]++
	}
	for _, state := range []string{"Waiting for input", "Failed", "Working", "Ready", "Idle", "Pending", "Resetting", "Suspended"} {
		if n := states[state]; n > 0 {
			v.States = append(v.States, kelosState{state, n})
		}
	}
	for i := range sessions {
		s := &sessions[i]
		if names[s.DisplayName] > 1 && s.DisplayName != s.Name {
			s.DisplayName += " (" + s.Name + ")"
		}
	}
	v.Sessions = sessions
	var managers map[string]string
	if k.metadata != nil {
		managers, err = k.metadata.managers(ctx)
		v.MetadataUnavailable = err != nil
	}
	v.Traffic = k.traffic(ctx, sessions, name)
	v.reportingLines(name, managers)
	if name == "" {
		return v
	}
	s := v.Selected
	if s == nil {
		v.Error = "That Session is unavailable. Select another Session."
		return v
	}
	if pr := s.PR(); pr != nil {
		for i := range sessions {
			peer := &sessions[i]
			if other := peer.PR(); other != nil && peer.Name != s.Name && strings.EqualFold(other.URL, pr.URL) {
				v.SharedPR = append(v.SharedPR, peer)
			}
		}
	}
	if s.ready() {
		v.History, err = k.history(ctx, *s.kelosSession)
		if err != nil {
			v.HistoryError = "Messages unavailable. Check read-only history support and access in Kelos Console."
		}
	} else {
		v.HistoryError = "Messages are available when the Session is ready."
	}
	return v
}

type kelosNode struct {
	*kelosSession
	Manager  *kelosNode
	Exchange *kelosPair
	Workers  []*kelosNode
	Current  bool
	Issue    string
}

func (node *kelosNode) Managers() []*kelosNode {
	var managers []*kelosNode
	for m := node.Manager; m != nil; m = m.Manager {
		managers = append(managers, m)
	}
	slices.Reverse(managers)
	return managers
}

// Each Session has at most one manager. Keep cyclic nodes at the root so
// every Session remains selectable without drawing a false reporting line.
func (v *kelosView) reportingLines(selected string, managers map[string]string) {
	nodes := make([]*kelosNode, len(v.Sessions))
	byUID := make(map[string]*kelosNode)
	for i := range v.Sessions {
		s := &v.Sessions[i]
		node := &kelosNode{kelosSession: s, Current: s.Name == selected}
		if node.Current {
			v.Selected = node
		}
		nodes[i] = node
		if s.UID != "" {
			byUID[s.UID] = node
		}
	}
	for _, node := range nodes {
		if managers[node.UID] == "" {
			continue
		}
		v.Reporting = true
		manager := byUID[managers[node.UID]]
		if manager == nil {
			node.Issue = "Manager not shown"
			continue
		}
		seen := make(map[*kelosNode]bool)
		for p := manager; p != nil && !seen[p]; p = byUID[managers[p.UID]] {
			if p == node {
				node.Issue = "Circular reporting line"
				break
			}
			seen[p] = true
		}
		if node.Issue == "" {
			node.Manager = manager
			manager.Workers = append(manager.Workers, node)
		}
	}
	// Only decorate established reporting lines. Either peer can be first
	// in the activity-ordered Session list.
	for _, pair := range v.Traffic.Pairs {
		left, right := byUID[pair.Left.UID], byUID[pair.Right.UID]
		if left == nil || right == nil {
			continue
		}
		switch {
		case right.Manager == left:
			right.Exchange = &pair
		case left.Manager == right:
			left.Exchange = &kelosPair{pair.Right, pair.Left, pair.Reverse, pair.Forward}
		}
	}
	for _, node := range nodes {
		if node.Manager == nil && len(node.Workers) > 0 {
			v.Roots = append(v.Roots, node)
		}
	}
	for _, node := range nodes {
		if node.Manager == nil && len(node.Workers) == 0 {
			v.Roots = append(v.Roots, node)
		}
	}
}
