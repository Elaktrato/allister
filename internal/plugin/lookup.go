package plugin

// Kind returns the manifest's kind with the key; ok is false when there is
// none.
func (m Manifest) Kind(key string) (kind KindDef, ok bool) {
	for _, k := range m.Kinds {
		if k.Key == key {
			return k, true
		}
	}
	return KindDef{}, false
}

// Field returns the kind's field with the key; ok is false when there is
// none (always for an empty key).
func (k KindDef) Field(key string) (field FieldDef, ok bool) {
	if key == "" {
		return FieldDef{}, false
	}
	for _, f := range k.Fields {
		if f.Key == key {
			return f, true
		}
	}
	return FieldDef{}, false
}

// Track returns the eligible progress with the key; ok is false when there
// is none.
func (p ProgressSpec) Track(key string) (def ProgressDef, ok bool) {
	for _, d := range p.Eligible {
		if d.Key == key {
			return d, true
		}
	}
	return ProgressDef{}, false
}
