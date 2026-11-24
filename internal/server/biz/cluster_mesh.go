package biz

import (
	"context"
	"sort"
	"strings"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/server/cluster"
)

// ResolveMeshPeerTarget inspects the authorized enabled channels matching
// (key, publicModel). If at least one authorized channel executes locally
// (RemoteOwner == ""), it returns ("", "", nil) so the request runs locally.
// Only when zero local-owned channels match and an authorized channel belongs
// to a remote owner configured in node.PeerMeshURLs does it return the peer
// owner ID and base URL for 1-hop mesh forwarding.
func (svc *ModelService) ResolveMeshPeerTarget(ctx context.Context, key *ent.APIKey, publicModel string, node cluster.Config) (string, string, error) {
	if svc == nil || svc.channelService == nil || len(node.PeerMeshURLs) == 0 {
		return "", "", nil
	}
	modelID := strings.TrimSpace(publicModel)
	if modelID == "" {
		return "", "", nil
	}
	bypassCtx := authz.WithSystemBypass(ctx, "cluster-mesh-peer-resolve")
	connections, err := svc.modelConnectionsForKey(bypassCtx, key, modelID)
	if err != nil || len(connections) == 0 {
		return "", "", err
	}

	enabledByID := make(map[int]*Channel)
	for _, ch := range svc.channelService.GetEnabledChannels() {
		if ch != nil && ch.Channel != nil {
			enabledByID[ch.ID] = ch
		}
	}

	type remoteCandidate struct {
		priority       int
		orderingWeight int
		channelID      int
		owner          string
		peerURL        string
	}
	var (
		remotes         []remoteCandidate
		hasLocal        bool
		bestLocalPrio   int
		bestLocalWeight int
	)

	for _, conn := range connections {
		if conn == nil || conn.Channel == nil {
			continue
		}
		ch := enabledByID[conn.Channel.ID]
		if ch == nil || ch.Status != channel.StatusEnabled || IsRawHTTPChannel(ch.Channel) || !KeyAllowsChannel(key, ch.ID, ch.Tags) {
			continue
		}
		hasAllowedModel := false
		for _, entry := range conn.Models {
			if GroupAllowsModel(key, entry.RequestModel) {
				hasAllowedModel = true
				break
			}
		}
		if !hasAllowedModel {
			continue
		}
		owner := strings.TrimSpace(ch.RemoteOwner)
		if owner == "" && node.Enabled {
			if placementOwner := strings.TrimSpace(node.Owner(ch.ID)); placementOwner != "" && placementOwner != node.NodeID {
				owner = placementOwner
			}
		}
		if owner == "" || (node.NodeID != "" && owner == node.NodeID) {
			if ch.Outbound == nil && len(ch.Outbounds) == 0 {
				continue
			}
			allowed, authErr := svc.channelService.AuthorizeExecutionChannel(bypassCtx, ch.ID, key)
			if authErr == nil && allowed {
				if !hasLocal || conn.Priority < bestLocalPrio || (conn.Priority == bestLocalPrio && ch.OrderingWeight > bestLocalWeight) {
					hasLocal = true
					bestLocalPrio = conn.Priority
					bestLocalWeight = ch.OrderingWeight
				}
			}
			continue
		}
		if peerURL := node.PeerMeshURL(owner); peerURL != "" {
			remotes = append(remotes, remoteCandidate{
				priority:       conn.Priority,
				orderingWeight: ch.OrderingWeight,
				channelID:      ch.ID,
				owner:          owner,
				peerURL:        peerURL,
			})
		}
	}

	if len(remotes) == 0 {
		return "", "", nil
	}
	sort.Slice(remotes, func(i, j int) bool {
		if remotes[i].priority != remotes[j].priority {
			return remotes[i].priority < remotes[j].priority
		}
		if remotes[i].orderingWeight != remotes[j].orderingWeight {
			return remotes[i].orderingWeight > remotes[j].orderingWeight
		}
		if remotes[i].owner != remotes[j].owner {
			return remotes[i].owner < remotes[j].owner
		}
		return remotes[i].channelID < remotes[j].channelID
	})
	if hasLocal {
		topRemote := remotes[0]
		// Local executes when it wins or ties on (priority ASC, orderingWeight DESC);
		// remote peer wins dynamically when configured with strictly better priority/weight.
		if bestLocalPrio < topRemote.priority || (bestLocalPrio == topRemote.priority && bestLocalWeight >= topRemote.orderingWeight) {
			return "", "", nil
		}
	}
	return remotes[0].owner, remotes[0].peerURL, nil
}
