package telemetry

import (
	"sync"
)

// ContextData is the telemetry package's view of a context set.
type ContextData struct {
	// Contexts maps context name -> property name -> property value.
	Contexts map[string]map[string]interface{}

	// Fingerprint, when valid, identifies this context set for the pre-queue
	// dedupe (see context_fingerprint.go). The zero value opts out.
	Fingerprint ContextFingerprint
}

// ContextShapeAggregator tracks the field types seen in evaluation contexts.
//
// The number of distinct (context name, field) pairs per window is capped
// (P6): once reached, a NEW pair is dropped; existing pairs still update.
type ContextShapeAggregator struct {
	mu        sync.Mutex
	shapes    map[string]map[string]int // context name -> field name -> field type
	fields    int
	maxFields int
}

// NewContextShapeAggregator creates a new aggregator with the default cap
// (DefaultMaxContextShapeFields fields per window).
func NewContextShapeAggregator() *ContextShapeAggregator {
	return NewContextShapeAggregatorWithCap(DefaultMaxContextShapeFields)
}

// NewContextShapeAggregatorWithCap creates a new aggregator holding at most
// maxFields (context name, field) pairs per window (<= 0 means the default).
func NewContextShapeAggregatorWithCap(maxFields int) *ContextShapeAggregator {
	return &ContextShapeAggregator{
		shapes:    make(map[string]map[string]int),
		maxFields: intOr(maxFields, DefaultMaxContextShapeFields),
	}
}

// Record observes a context set and records its field types.
func (a *ContextShapeAggregator) Record(ctx ContextData) {
	a.record(ctx)
}

// record is Record plus what the pre-queue dedupe needs to know:
//
//   - complete: every field of ctx is now stored with ctx's type (the cap
//     dropped nothing), so recording an identical context again changes
//     nothing until the shapes are cleared or a field changes type.
//   - retyped: a field that was already stored changed type. Contexts recorded
//     earlier with the old type would now change it back, so they are no
//     longer no-ops.
func (a *ContextShapeAggregator) record(ctx ContextData) (complete, retyped bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	complete = true
	for name, props := range ctx.Contexts {
		fields, ok := a.shapes[name]
		if !ok && a.fields < a.maxFields {
			fields = make(map[string]int)
			a.shapes[name] = fields
		}
		if fields == nil && len(props) == 0 {
			complete = false // cap reached: the context name itself was not stored
		}
		for field, value := range props {
			previous, known := fields[field]
			if !known {
				if a.fields >= a.maxFields {
					complete = false
					continue // cap reached: drop the new field (P6)
				}
				if fields == nil {
					fields = make(map[string]int)
					a.shapes[name] = fields
				}
				a.fields++
			}
			fieldType := inferFieldType(value)
			if known && previous != fieldType {
				retyped = true
			}
			fields[field] = fieldType
		}
	}
	return complete, retyped
}

// GetAndClear returns the current shapes and resets state. Returns nil if empty.
func (a *ContextShapeAggregator) GetAndClear() *TelemetryEvent {
	a.mu.Lock()
	defer a.mu.Unlock()

	if len(a.shapes) == 0 {
		return nil
	}

	shapes := make([]ContextShape, 0, len(a.shapes))
	for name, fields := range a.shapes {
		shapes = append(shapes, ContextShape{
			Name:       name,
			FieldTypes: fields,
		})
	}

	event := &TelemetryEvent{
		ContextShapes: &ContextShapes{
			Shapes: shapes,
		},
	}

	a.shapes = make(map[string]map[string]int)
	a.fields = 0
	return event
}

// ShapeValue returns a stand-in for v with the same inferFieldType, for
// recording a context in shapes-only mode. It never shares memory with v (so
// the caller may keep writing to its own maps and slices), and it never
// reflects on v or calls v's methods.
func ShapeValue(v interface{}) interface{} {
	switch v.(type) {
	case bool, int, int32, int64, float32, float64:
		return v
	case []string, []interface{}:
		return []interface{}(nil)
	default:
		return ""
	}
}

// inferFieldType returns the telemetry field type code for a value.
func inferFieldType(v interface{}) int {
	switch v.(type) {
	case bool:
		return FieldTypeBool
	case int, int32, int64:
		return FieldTypeInt
	case float32, float64:
		return FieldTypeDouble
	case []string, []interface{}:
		return FieldTypeArray
	default:
		return FieldTypeString
	}
}
