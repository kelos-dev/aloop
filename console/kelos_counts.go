package console

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"
)

type kelosTraffic struct {
	Pairs   []kelosPair
	Matched int
	Error   string
}

type kelosPair struct {
	Left, Right      *kelosSession
	Forward, Reverse int64
}

type kelosPeerGroup struct {
	Session *kelosSession
	Pairs   []kelosPair
}

// Limit the peer panel only. The map needs every exchange on a reporting line.
const kelosPeerLimit = 200

func (traffic kelosTraffic) More() bool {
	return len(traffic.Pairs) > kelosPeerLimit
}

// Group connections by one endpoint so every exchange appears exactly once.
func (traffic kelosTraffic) Groups() []*kelosPeerGroup {
	var groups []*kelosPeerGroup
	bySession := make(map[*kelosSession]*kelosPeerGroup)
	for _, pair := range traffic.Pairs[:min(len(traffic.Pairs), kelosPeerLimit)] {
		group := bySession[pair.Left]
		if group == nil {
			group = &kelosPeerGroup{Session: pair.Left}
			groups = append(groups, group)
			bySession[pair.Left] = group
		}
		group.Pairs = append(group.Pairs, pair)
	}
	return groups
}

type agoraCounts struct {
	Agents []agoraAgent
	Pairs  []agoraPair
}

type agoraAgent struct{ Handle, Description string }
type agoraPair struct {
	Sender, Recipient string
	Count             int64
}

func (k *Kelos) traffic(ctx context.Context, sessions []kelosSession, selected string) kelosTraffic {
	if k.countsOrigin == "" {
		return kelosTraffic{Error: "Message counts unavailable. No Agora counts source configured."}
	}
	descriptions := make([]string, 0, len(sessions))
	pods := make(map[string]*kelosSession)
	for i := range sessions {
		s := &sessions[i]
		// Kelos rewrites longer workload names before adding the Pod ordinal.
		if len(s.Name) > 52 {
			continue
		}
		description := "Kelos Pod " + s.Name + "-0"
		descriptions = append(descriptions, description)
		pods[description] = s
	}
	if len(descriptions) == 0 {
		return kelosTraffic{}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Agora takes a read-only filter in the body to keep Pod labels out of URLs.
	body, _ := json.Marshal(map[string][]string{"descriptions": descriptions})
	req, err := http.NewRequestWithContext(ctx, "POST", k.countsOrigin+"/v1/message-counts", bytes.NewReader(body))
	unavailable := kelosTraffic{Error: "Agora message counts unavailable. Check access or refresh."}
	if err != nil {
		return unavailable
	}
	req.Header.Set("Content-Type", "application/json")
	var counts agoraCounts
	if k.readJSON(req, "counts", k.countsToken, 8<<20, &counts) != nil {
		return unavailable
	}
	result, ok := counts.match(pods, sessions, selected)
	if !ok {
		kelosFailure(ctx, "counts", nil, "invalid_counts")
		return unavailable
	}
	return result
}

// Agora counts distinct retained deliveries per recipient. Only a pair of
// uniquely matched handles can have a known zero in the opposite direction.
func (counts agoraCounts) match(pods map[string]*kelosSession, sessions []kelosSession, selected string) (kelosTraffic, bool) {
	if counts.Agents == nil || counts.Pairs == nil {
		return kelosTraffic{}, false
	}
	handles := make(map[string]*kelosSession)
	for _, agent := range counts.Agents {
		s := pods[agent.Description]
		if agent.Handle == "" || s == nil || handles[agent.Handle] != nil {
			return kelosTraffic{}, false
		}
		handles[agent.Handle] = s
		delete(pods, agent.Description)
	}
	type direction struct{ from, to *kelosSession }
	deliveries := make(map[direction]int64)
	for _, pair := range counts.Pairs {
		from, to := handles[pair.Sender], handles[pair.Recipient]
		key := direction{from, to}
		if from == nil || to == nil || from == to || pair.Count <= 0 || deliveries[key] != 0 {
			return kelosTraffic{}, false
		}
		deliveries[key] = pair.Count
	}
	for _, s := range handles {
		s.Matched = true
	}
	result := kelosTraffic{Matched: len(handles)}
	for i := range sessions {
		for j := i + 1; j < len(sessions); j++ {
			left, right := &sessions[i], &sessions[j]
			forward, reverse := deliveries[direction{left, right}], deliveries[direction{right, left}]
			if forward != 0 || reverse != 0 {
				result.Pairs = append(result.Pairs, kelosPair{left, right, forward, reverse})
			}
		}
	}
	slices.SortStableFunc(result.Pairs, func(a, b kelosPair) int {
		aSelected := a.Left.Name == selected || a.Right.Name == selected
		bSelected := b.Left.Name == selected || b.Right.Name == selected
		if aSelected != bSelected {
			if aSelected {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.Forward+b.Reverse, a.Forward+a.Reverse)
	})
	return result, true
}
