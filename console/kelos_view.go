package console

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
)

type kelosView struct {
	Namespace, Error, HistoryError string
	Sessions                       []kelosSession
	Roots                          []*kelosNode
	Selected                       *kelosNode
	Reporting, MetadataUnavailable bool
	Edges                          []kelosEdge
	History                        kelosHistory
	CanSuspend, CanResume, More    bool
}

type kelosEdge struct {
	Label, Session, State string
	Deliveries, Message   int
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
	for i := range sessions {
		sessions[i].LastActivityAt = sessions[i].LastActivityAt.In(location)
	}
	v.Sessions = sessions
	if name == "" {
		for _, state := range []string{"Waiting for input", "Working", "Ready", "Idle"} {
			if i := slices.IndexFunc(sessions, func(s kelosSession) bool { return s.State() == state }); i >= 0 {
				name = sessions[i].Name
				break
			}
		}
		if name == "" {
			name = sessions[0].Name
		}
	}
	var managers map[string]string
	if k.metadata != nil {
		managers, err = k.metadata.managers(ctx)
		v.MetadataUnavailable = err != nil
	}
	v.reportingLines(name, managers)
	s := v.Selected
	if s == nil {
		v.Error = "That Session is unavailable. Select another Session."
		return v
	}
	v.CanSuspend = k.manage && s.can("suspend")
	v.CanResume = k.manage && s.can("resume")
	if s.ready() {
		v.History, err = k.history(ctx, *s.kelosSession)
		if err != nil {
			v.HistoryError = "Could not load all messages. Refresh to retry."
		}
	} else {
		v.HistoryError = "Messages are available when the Session is ready."
	}
	v.connections()
	return v
}

func (v *kelosView) connections() {
	pods := make(map[string]kelosSession)
	for _, s := range v.Sessions {
		// Kelos truncates longer workload names before adding the Pod ordinal.
		if s.Name != v.Selected.Name && len(s.Name) <= 52 {
			pods["Kelos Pod "+s.Name+"-0"] = s
		}
	}
	senders := make(map[string]int)
	for i, m := range v.History.Messages {
		if m.Handle == "" {
			continue
		}
		if j, ok := senders[m.Handle]; ok {
			v.Edges[j].Deliveries++
			continue
		}
		edge := kelosEdge{Label: m.Sender, Deliveries: 1, Message: i}
		// A Pod label offers navigation only. Never use it to authorize actions.
		if peer, ok := pods[m.Sender]; ok {
			edge.Session, edge.State = peer.Name, peer.State()
		}
		senders[m.Handle] = len(v.Edges)
		v.Edges = append(v.Edges, edge)
	}
	if pr := v.Selected.PR(); pr != nil {
		for _, peer := range v.Sessions {
			if other := peer.PR(); other != nil && peer.Name != v.Selected.Name && strings.EqualFold(other.URL, pr.URL) {
				v.Edges = append(v.Edges, kelosEdge{Label: peer.DisplayName, Session: peer.Name, State: peer.State()})
			}
		}
	}
}

type kelosNode struct {
	*kelosSession
	Manager *kelosNode
	Workers []*kelosNode
	Current bool
	Issue   string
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
