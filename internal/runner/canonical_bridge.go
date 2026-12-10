package runner

import (
	"math"
	"sort"
	"strings"

	"github.com/hoxiai/hoxi/internal/canonical"
)

// NativeTodoItem transfers a persisted todowrite item across the runner-engine boundary.
type NativeTodoItem = canonical.TodoItem

// NativeMessage represents one canonical message passed into NativeEngine.
type NativeMessage = canonical.Message

// NativeContentBlock represents one content block inside NativeMessage.
type NativeContentBlock = canonical.ContentBlock

func canonicalIsMutatingTool(toolName string, input map[string]interface{}) bool {
	return canonical.IsMutatingToolCall(toolName, input)
}

func canonicalStringMeta(meta map[string]interface{}, key string) string {
	return canonical.StringMeta(meta, key)
}

func canonicalIntMeta(meta map[string]interface{}, key string) int {
	return canonical.IntMeta(meta, key)
}

func appendCanonicalToolOutputNotice(base, notice string) string {
	notice = strings.TrimSpace(notice)
	if notice == "" {
		return base
	}
	trimmed := strings.TrimRight(base, "\n")
	if trimmed == "" {
		return notice
	}
	return trimmed + "\n\n" + notice
}

func canonicalAppendMessage(msgs []NativeMessage, role string, blocks []NativeContentBlock) []NativeMessage {
	return canonical.AppendMessage(msgs, role, blocks)
}

func canonicalKeepReasoningAffinity(
	turnProviderID, turnModelID, partText string,
	partMeta map[string]interface{},
	targetProviderID, targetModelID string,
) (string, bool) {
	return canonical.KeepReasoningAffinity(turnProviderID, turnModelID, partText, partMeta, targetProviderID, targetModelID)
}

func canonicalSameProducerModel(turnProviderID, turnModelID, targetProviderID, targetModelID string) bool {
	return canonical.SameProducerModel(turnProviderID, turnModelID, targetProviderID, targetModelID)
}

func buildNativeTextMeta(evt NativeEvent) map[string]interface{} {
	phase := stringMetaField(evt.Metadata, "phase")
	blockOrder := intMetaField(evt.Metadata, "blockOrder")
	if evt.Step <= 0 && phase == "" && blockOrder <= 0 {
		return nil
	}
	meta := map[string]interface{}{}
	if evt.Step > 0 {
		meta["step"] = evt.Step
	}
	if phase != "" {
		meta["phase"] = phase
	}
	if blockOrder > 0 {
		meta["blockOrder"] = blockOrder
	}
	return meta
}

func buildNativeReasoningMeta(providerID, modelID string, evt NativeEvent) map[string]interface{} {
	meta := map[string]interface{}{
		"providerID": providerID,
		"modelID":    modelID,
	}
	if evt.Step > 0 {
		meta["step"] = evt.Step
	}
	if strings.TrimSpace(evt.Signature) != "" {
		meta["signature"] = strings.TrimSpace(evt.Signature)
	}
	if rd := stringMetaField(evt.Metadata, "redactedData"); rd != "" {
		meta["redactedData"] = rd
	}
	if boolMetaField(evt.Metadata, "signatureInvalidated") {
		meta["signatureInvalidated"] = true
	}
	if boolMetaField(evt.Metadata, "discarded") {
		meta["discarded"] = true
	}
	if blockOrder := intMetaField(evt.Metadata, "blockOrder"); blockOrder > 0 {
		meta["blockOrder"] = blockOrder
	}
	return meta
}

type indexedMessagePart struct {
	origIdx int
	part    MessagePart
}

func partBlockOrder(p MessagePart) int {
	if ord := intMetaField(p.Metadata, "blockOrder"); ord > 0 {
		return ord
	}
	if p.State != nil {
		if ord := intMetaField(p.State.Metadata, "blockOrder"); ord > 0 {
			return ord
		}
	}
	return 0
}

// orderAssistantTurnStepParts restores the live intra-step block sequence
// (thinking, commentary text, tool_use, interleaved text) when blockOrder
// metadata is recorded, while preserving original part indices for media lookup.
func orderAssistantTurnStepParts(parts []MessagePart) []indexedMessagePart {
	out := make([]indexedMessagePart, len(parts))
	for i, p := range parts {
		out[i] = indexedMessagePart{origIdx: i, part: p}
	}
	for i := 0; i < len(out); {
		if out[i].part.Type == "compaction" {
			i++
			continue
		}
		step := partStep(out[i].part)
		if step <= 0 {
			i++
			continue
		}
		j := i + 1
		hasOrder := partBlockOrder(out[i].part) > 0
		for j < len(out) && out[j].part.Type != "compaction" && partStep(out[j].part) == step {
			if partBlockOrder(out[j].part) > 0 {
				hasOrder = true
			}
			j++
		}
		if hasOrder && j-i > 1 {
			sub := out[i:j]
			sort.SliceStable(sub, func(a, b int) bool {
				oa := partBlockOrder(sub[a].part)
				ob := partBlockOrder(sub[b].part)
				if oa <= 0 {
					oa = math.MaxInt
				}
				if ob <= 0 {
					ob = math.MaxInt
				}
				return oa < ob
			})
		}
		i = j
	}
	return out
}
