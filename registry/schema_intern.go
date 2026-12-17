package registry

import (
	"hash/maphash"
	"math"
	"math/bits"
	"reflect"
	"runtime"
	"sync"
	"unsafe"
	"weak"

	"github.com/google/jsonschema-go/jsonschema"
)

// Registered schemas are immutable, so registrations of equal schemas
// share one copy and one resolution, across every Registry in the process.
// A host that opens many registries (one per lab, or per test) would
// otherwise keep a private deep copy and resolution of every built-in
// schema in each of them.
//
// Entries are weak: one lives as long as some registration still holds its
// resolution, then its cleanup drops it from the table.
var schemaTable = struct {
	sync.Mutex
	seed    maphash.Seed
	buckets map[uint64][]weak.Pointer[jsonschema.Resolved]
}{seed: maphash.MakeSeed(), buckets: map[uint64][]weak.Pointer[jsonschema.Resolved]{}}

// internSchema returns a registry-owned copy of s and its resolution. The
// copy is shared with every other registration of a schema deeply equal to
// s, and nothing outside the registry holds a reference to it.
func internSchema(s *jsonschema.Schema) (*jsonschema.Schema, *jsonschema.Resolved, error) {
	if s == nil {
		return nil, nil, nil
	}
	key, ok := hashSchema(s)
	if !ok {
		// A cycle: Resolve rejects it, so report its error.
		cp := cloneSchema(s)
		res, err := resolveSchema(cp)
		return cp, res, err
	}
	if res := lookupSchema(key, s); res != nil {
		return res.Schema(), res, nil
	}
	cp := cloneSchema(s)
	res, err := resolveSchema(cp)
	if err != nil {
		return nil, nil, err
	}
	schemaTable.Lock()
	defer schemaTable.Unlock()
	// Another registration may have added an equal schema meanwhile.
	for _, wp := range schemaTable.buckets[key] {
		if r := wp.Value(); r != nil && reflect.DeepEqual(r.Schema(), s) {
			return r.Schema(), r, nil
		}
	}
	schemaTable.buckets[key] = append(schemaTable.buckets[key], weak.Make(res))
	runtime.AddCleanup(res, pruneSchemaBucket, key)
	return cp, res, nil
}

func lookupSchema(key uint64, s *jsonschema.Schema) *jsonschema.Resolved {
	schemaTable.Lock()
	var live []*jsonschema.Resolved
	for _, wp := range schemaTable.buckets[key] {
		if r := wp.Value(); r != nil {
			live = append(live, r)
		}
	}
	schemaTable.Unlock()
	// Compare outside the lock: the shared copies are never mutated.
	for _, r := range live {
		if reflect.DeepEqual(r.Schema(), s) {
			return r
		}
	}
	return nil
}

func pruneSchemaBucket(key uint64) {
	schemaTable.Lock()
	defer schemaTable.Unlock()
	kept := schemaTable.buckets[key][:0]
	for _, wp := range schemaTable.buckets[key] {
		if wp.Value() != nil {
			kept = append(kept, wp)
		}
	}
	if len(kept) == 0 {
		delete(schemaTable.buckets, key)
	} else {
		schemaTable.buckets[key] = kept
	}
}

// hashSchema hashes s so that deeply equal schemas hash alike. It reports
// false when s contains a cycle.
func hashSchema(s *jsonschema.Schema) (uint64, bool) {
	h := schemaHasher{onPath: map[unsafe.Pointer]bool{}}
	if !h.value(reflect.ValueOf(s)) {
		return 0, false
	}
	return h.sum, true
}

// schemaHasher folds a value into sum. Map entries are combined by
// addition, so their order does not matter.
type schemaHasher struct {
	sum    uint64
	onPath map[unsafe.Pointer]bool
}

// mix folds each part into sum. Equal schemas are confirmed with
// reflect.DeepEqual, so the hash only has to spread them across buckets.
func (h *schemaHasher) mix(parts ...uint64) {
	for _, p := range parts {
		h.sum = bits.RotateLeft64(h.sum^p, 27)*0x9e3779b97f4a7c15 + 0x632be59bd9b4e019
	}
}

func (h *schemaHasher) str(s string) uint64 {
	return maphash.String(schemaTable.seed, s)
}

func (h *schemaHasher) value(v reflect.Value) bool {
	h.mix(uint64(v.Kind()))
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return true
		}
		if v.Kind() == reflect.Slice && v.Len() == 0 {
			return true
		}
		p := v.UnsafePointer()
		if h.onPath[p] {
			return false
		}
		h.onPath[p] = true
		defer delete(h.onPath, p)
	}
	switch v.Kind() {
	case reflect.Pointer:
		return h.value(v.Elem())
	case reflect.Interface:
		if v.IsNil() {
			return true
		}
		h.mix(h.str(v.Elem().Type().String()))
		return h.value(v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			if !h.value(v.Field(i)) {
				return false
			}
		}
	case reflect.Slice, reflect.Array:
		h.mix(uint64(v.Len()))
		for i := range v.Len() {
			if !h.value(v.Index(i)) {
				return false
			}
		}
	case reflect.Map:
		var total uint64
		for it := v.MapRange(); it.Next(); {
			entry := schemaHasher{onPath: h.onPath}
			if !entry.value(it.Key()) || !entry.value(it.Value()) {
				return false
			}
			total += entry.sum
		}
		h.mix(uint64(v.Len()), total)
	case reflect.String:
		h.mix(h.str(v.String()))
	case reflect.Bool:
		if v.Bool() {
			h.mix(1)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		h.mix(uint64(v.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		h.mix(v.Uint())
	case reflect.Float32, reflect.Float64:
		h.mix(math.Float64bits(v.Float()))
	}
	// Other kinds (funcs, channels) add only their kind: DeepEqual decides.
	return true
}
