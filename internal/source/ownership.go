package source

import (
	"context"
	"path/filepath"

	"github.com/motoki317/agtlog/internal/model"
)

type requestOwnershipKey struct {
	agent                      model.AgentKind
	messageID, requestID       string
	codexSummary               bool
	offset                     int64
	model, speed               string
	input, output              int64
	cacheCreation5m            int64
	cacheCreation1h, cacheRead int64
	inputIncludesCacheRead     bool
	hasLoggedCost              bool
	loggedCost                 float64
}

// AttributeOwnership recomputes the Duplicated fields of every session in place.
// The earliest-started session owns a request that several sessions share. See
// docs/ADR/20260724-cross-session-cost-dedup.md.
func AttributeOwnership(sessions []*model.Session) {
	_ = attributeOwnershipContext(context.Background(), sessions)
}

func attributeOwnershipContext(ctx context.Context, sessions []*model.Session) error {
	requests := 0
	for _, session := range sessions {
		if session != nil {
			requests += len(session.Requests)
		}
	}
	owners := make(map[requestOwnershipKey]*model.Session, requests)
	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return err
		}
		if session == nil {
			continue
		}
		session.DuplicatedUSD = 0
		session.DuplicatedUsage = model.Usage{}
		session.DuplicatedCount = 0
		session.DuplicatedRequests = nil
		session.DuplicatedOwners = nil
		for _, request := range session.Requests {
			if err := ctx.Err(); err != nil {
				return err
			}
			key, ok := ownershipKey(session, request)
			if !ok {
				continue
			}
			if owner := owners[key]; owner == nil || sessionStartedEarlier(session, owner) {
				owners[key] = session
			}
		}
	}

	for _, session := range sessions {
		if err := ctx.Err(); err != nil {
			return err
		}
		if session == nil {
			continue
		}
		ownerIndexes := make(map[*model.Session]int)
		for index, request := range session.Requests {
			if err := ctx.Err(); err != nil {
				return err
			}
			key, ok := ownershipKey(session, request)
			if !ok {
				continue
			}
			owner := owners[key]
			if owner == nil || owner == session {
				continue
			}
			session.DuplicatedUSD += request.USD
			session.DuplicatedUsage = session.DuplicatedUsage.Add(request.Usage)
			session.DuplicatedCount++
			if session.DuplicatedRequests == nil {
				session.DuplicatedRequests = make([]bool, len(session.Requests))
			}
			session.DuplicatedRequests[index] = true
			ownerIndex, exists := ownerIndexes[owner]
			if !exists {
				ownerIndex = len(session.DuplicatedOwners)
				ownerIndexes[owner] = ownerIndex
				session.DuplicatedOwners = append(session.DuplicatedOwners, model.DuplicateOwner{
					SessionID: owner.ID,
					Title:     owner.Title,
				})
			}
			session.DuplicatedOwners[ownerIndex].USD += request.USD
			session.DuplicatedOwners[ownerIndex].Count++
		}
	}
	return nil
}

func ownershipKey(session *model.Session, request model.RequestUsage) (requestOwnershipKey, bool) {
	key := requestOwnershipKey{agent: session.Agent, messageID: request.MessageID, requestID: request.RequestID}
	if request.MessageID != "" {
		return key, true
	}
	// Codex requests carry no MessageID. Two copies of one Codex session can differ
	// as files but share billed ledger entries at the same offsets, so the session
	// ID, record offset, and usage fields form the key.
	if session.Agent != model.AgentCodex || session.ID == "" {
		return requestOwnershipKey{}, false
	}
	key.messageID = session.ID
	key.codexSummary = true
	key.offset = request.Offset
	key.model = request.Usage.Model
	key.speed = request.Usage.Speed
	key.input = request.Usage.InputTokens
	key.output = request.Usage.OutputTokens
	key.cacheCreation5m = request.Usage.CacheCreation5mTokens
	key.cacheCreation1h = request.Usage.CacheCreation1hTokens
	key.cacheRead = request.Usage.CacheReadTokens
	key.inputIncludesCacheRead = request.Usage.InputIncludesCacheRead
	if request.Usage.CostUSD != nil {
		key.hasLoggedCost = true
		key.loggedCost = *request.Usage.CostUSD
	}
	return key, true
}

func sessionStartedEarlier(candidate, current *model.Session) bool {
	if !candidate.StartedAt.Equal(current.StartedAt) {
		return candidate.StartedAt.Before(current.StartedAt)
	}
	if candidate.ID != current.ID {
		return candidate.ID < current.ID
	}
	return filepath.Clean(candidate.Path) < filepath.Clean(current.Path)
}
