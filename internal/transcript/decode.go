package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"sync"
)

type Pair struct {
	Key   string
	Value *Value
}

// Value is an order-preserving JSON tree. Scalars retain json.Number precision.
type Value struct {
	Object            []Pair
	Array             []*Value
	Scalar            any
	IsObject, IsArray bool
}

func Decode(b []byte) (*Value, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, e := decode(d, 0)
	if e != nil {
		return nil, e
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, fmt.Errorf("trailing JSON")
	}
	if !v.IsObject {
		return nil, fmt.Errorf("row is not an object")
	}
	return v, nil
}
func decode(d *json.Decoder, depth int) (*Value, error) {
	if depth > 256 {
		return nil, fmt.Errorf("JSON depth exceeded")
	}
	t, e := d.Token()
	if e != nil {
		return nil, e
	}
	v := &Value{}
	switch t {
	case json.Delim('{'):
		v.IsObject = true
		for d.More() {
			k, e := d.Token()
			if e != nil {
				return nil, e
			}
			x, e := decode(d, depth+1)
			if e != nil {
				return nil, e
			}
			v.Object = append(v.Object, Pair{k.(string), x})
		}
		_, e = d.Token()
	case json.Delim('['):
		v.IsArray = true
		for d.More() {
			x, e := decode(d, depth+1)
			if e != nil {
				return nil, e
			}
			v.Array = append(v.Array, x)
		}
		_, e = d.Token()
	default:
		v.Scalar = t
	}
	return v, e
}
func (v *Value) Get(keys ...string) *Value {
	for _, k := range keys {
		if v == nil {
			return nil
		}
		var next *Value
		for _, p := range v.Object {
			if p.Key == k {
				next = p.Value
				break
			}
		}
		v = next
	}
	return v
}
func (v *Value) String() string {
	if v == nil {
		return ""
	}
	s, _ := v.Scalar.(string)
	return s
}
func (v *Value) Bool() bool {
	if v == nil {
		return false
	}
	b, _ := v.Scalar.(bool)
	return b
}
func (v *Value) Int() int {
	if v == nil {
		return 0
	}
	switch n := v.Scalar.(type) {
	case json.Number:
		i, _ := strconv.Atoi(string(n))
		return i
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}
func (v *Value) List() []*Value {
	if v == nil {
		return nil
	}
	return v.Array
}
func (v *Value) Pairs() []Pair {
	if v == nil {
		return nil
	}
	return v.Object
}
func (v *Value) Has(k string) bool { return v.Get(k) != nil }
func (v *Value) MarshalJSON() ([]byte, error) {
	if v == nil {
		return []byte("null"), nil
	}
	if v.IsObject {
		var b bytes.Buffer
		b.WriteByte('{')
		for i, p := range v.Object {
			if i > 0 {
				b.WriteByte(',')
			}
			k, _ := json.Marshal(p.Key)
			b.Write(k)
			b.WriteByte(':')
			x, e := json.Marshal(p.Value)
			if e != nil {
				return nil, e
			}
			b.Write(x)
		}
		b.WriteByte('}')
		return b.Bytes(), nil
	}
	if v.IsArray {
		return json.Marshal(v.Array)
	}
	return json.Marshal(v.Scalar)
}

// Counts accepts only schema names. Snapshot returns an independent copy.
type Counts struct {
	mu     sync.Mutex
	values map[string]int
}

func (c *Counts) Add(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.values == nil {
		c.values = map[string]int{}
	}
	c.values[name]++
}
func (c *Counts) Snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]int{}
	for k, v := range c.values {
		out[k] = v
	}
	return out
}
