package platforms

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"math"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	ninferV4HeaderBytes   = 16
	ninferV4SectionBytes  = 24
	ninferV4RequiredCount = 11
)

type (
	ninferV4Package struct {
		directory map[string]any
		files     []ninferFileRecord
		extents   []ninferExtent
	}
	ninferV4Object struct {
		id       string
		kind     string
		offset   uint64
		bytes    uint64
		elements uint64
	}
	ninferV4Part struct {
		object     uint32
		begin, end uint64
	}
	ninferV4Binding struct {
		name  string
		value map[string]any
	}
)

func DecodeNinferV4Directory(raw []byte, entryFilename string) (map[string]any, bool) {
	pkg, ok := decodeNinferV4Package(raw, entryFilename)
	if !ok {
		return nil, false
	}
	return pkg.directory, true
}

func decodeNinferV4Package(raw []byte, entryFilename string) (ninferV4Package, bool) {
	var out ninferV4Package
	sections, ok := decodeNinferV4Sections(raw)
	if !ok {
		return out, false
	}
	pool := sections[1]
	if len(pool) == 0 || pool[0] != 0 {
		return out, false
	}
	str := func(ref uint32) (string, bool) { return ninferV4String(pool, ref) }
	files, payloadBytes, ok := decodeNinferV4Files(sections[2], str, entryFilename)
	if !ok {
		return out, false
	}
	shapes := decodeNinferV4Shapes(sections[4])
	objects, infos, objIndex, ok := decodeNinferV4Objects(sections[3], shapes, str, payloadBytes)
	if !ok || len(objects) == 0 || len(sections[11]) != 64+32*len(objects) {
		return out, false
	}
	parts, ok := decodeNinferV4Parts(sections[6], len(infos))
	if !ok {
		return out, false
	}
	bindings, bindingNames, ok := decodeNinferV4NamedBindings(sections[5], str, parts, infos, true)
	if !ok {
		return out, false
	}
	auxBindings, _, ok := decodeNinferV4NamedBindings(sections[8], str, parts, infos, false)
	if !ok {
		return out, false
	}
	uses, ok := decodeNinferV4Uses(sections[7], str, auxBindings, bindingNames)
	if !ok {
		return out, false
	}
	components, metadata, provenance, ok := decodeNinferV4Cold(sections[9], objIndex, infos)
	if !ok || !mergeNinferV4HotProfiles(sections[13], str, components, infos) {
		return out, false
	}
	extents, ok := decodeNinferV4Extents(sections[10], payloadBytes, infos)
	if !ok {
		return out, false
	}
	bindingsMap := make(map[string]any, len(bindings))
	for _, binding := range bindings {
		bindingsMap[binding.name] = binding.value
	}
	fileEntries := make([]any, len(files))
	for i, file := range files {
		var path any
		if file.path != nil {
			path = *file.path
		}
		fileEntries[i] = map[string]any{"path": path, "payload_bytes": file.payloadBytes}
	}
	dir := map[string]any{
		"components": components,
		"objects":    objects,
		"bindings":   bindingsMap,
		"uses":       uses,
		"files":      fileEntries,
	}
	if metadata != nil {
		dir["metadata"] = metadata
	}
	if provenance != nil {
		dir["provenance"] = provenance
	}
	return ninferV4Package{directory: dir, files: files, extents: extents}, true
}

func decodeNinferV4Sections(raw []byte) (map[uint32][]byte, bool) {
	if len(raw) < ninferV4HeaderBytes {
		return nil, false
	}
	count := binary.LittleEndian.Uint32(raw[0:4])
	if binary.LittleEndian.Uint32(raw[4:8]) != 0 ||
		binary.LittleEndian.Uint32(raw[8:12]) != crc32.ChecksumIEEE(raw[16:]) ||
		binary.LittleEndian.Uint32(raw[12:16]) != 0 ||
		uint64(count) > uint64(len(raw)-ninferV4HeaderBytes)/ninferV4SectionBytes {
		return nil, false
	}
	at := ninferV4HeaderBytes + int(count)*ninferV4SectionBytes
	sections := make(map[uint32][]byte, count)
	for i := 0; i < int(count); i++ {
		off := ninferV4HeaderBytes + i*ninferV4SectionBytes
		tag := binary.LittleEndian.Uint32(raw[off : off+4])
		flags := binary.LittleEndian.Uint32(raw[off+4 : off+8])
		start := binary.LittleEndian.Uint64(raw[off+8 : off+16])
		size := binary.LittleEndian.Uint64(raw[off+16 : off+24])
		wantFlags := uint32(0)
		if tag >= 1 && tag <= ninferV4RequiredCount {
			wantFlags = 1
		}
		if _, dup := sections[tag]; dup || flags != wantFlags || start != uint64(at) || size > uint64(len(raw)-at) {
			return nil, false
		}
		sections[tag] = raw[at : at+int(size)]
		at += int(size)
	}
	if at != len(raw) {
		return nil, false
	}
	for tag := uint32(1); tag <= ninferV4RequiredCount; tag++ {
		if _, ok := sections[tag]; !ok {
			return nil, false
		}
	}
	for tag, width := range map[uint32]int{2: 12, 3: 48, 4: 8, 5: 12, 6: 20, 7: 20, 8: 12, 10: 32} {
		if len(sections[tag])%width != 0 {
			return nil, false
		}
	}
	if v, exists := sections[12]; exists && len(v) == 0 {
		return nil, false
	}
	if v, exists := sections[13]; exists && (len(v) == 0 || len(v)%8 != 0) {
		return nil, false
	}
	return sections, true
}

func ninferV4String(pool []byte, ref uint32) (string, bool) {
	if ref == 0 || uint64(ref) >= uint64(len(pool)) || pool[ref-1] != 0 {
		return "", false
	}
	rest := pool[ref:]
	end := bytes.IndexByte(rest, 0)
	if end <= 0 || !utf8.Valid(rest[:end]) {
		return "", false
	}
	return string(rest[:end]), true
}

func validNinferV4ID(s string) bool {
	return s != "" && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func validNinferV4Sibling(name string) bool {
	return validNinferV4ID(name) && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

func decodeNinferV4Files(data []byte, str func(uint32) (string, bool), entryFilename string) ([]ninferFileRecord, int64, bool) {
	files := make([]ninferFileRecord, 0, len(data)/12)
	names := map[string]bool{entryFilename: true}
	var total uint64
	for off := 0; off < len(data); off += 12 {
		pathRef := binary.LittleEndian.Uint32(data[off : off+4])
		payload := binary.LittleEndian.Uint64(data[off+4 : off+12])
		if payload == 0 || payload > math.MaxInt64 || total > math.MaxUint64-payload {
			return nil, 0, false
		}
		total += payload
		var path *string
		if len(files) == 0 {
			if pathRef != 0 {
				return nil, 0, false
			}
		} else {
			name, ok := str(pathRef)
			if !ok || !validNinferV4Sibling(name) || names[name] {
				return nil, 0, false
			}
			names[name] = true
			path = &name
		}
		files = append(files, ninferFileRecord{path: path, payloadBytes: int64(payload)})
	}
	if len(files) == 0 || total > math.MaxInt64 {
		return nil, 0, false
	}
	return files, int64(total), true
}

func decodeNinferV4Shapes(data []byte) []uint64 {
	out := make([]uint64, len(data)/8)
	for i := range out {
		out[i] = binary.LittleEndian.Uint64(data[i*8 : i*8+8])
	}
	return out
}

func decodeNinferV4Objects(data []byte, shapes []uint64, str func(uint32) (string, bool), payloadBytes int64) ([]any, []ninferV4Object, map[string]int, bool) {
	objects := make([]any, 0, len(data)/48)
	infos := make([]ninferV4Object, 0, len(data)/48)
	index := make(map[string]int, len(data)/48)
	limit, previousEnd := uint64(payloadBytes), uint64(0)
	for off := 0; off < len(data); off += 48 {
		idRef := binary.LittleEndian.Uint32(data[off : off+4])
		fmtRef := binary.LittleEndian.Uint32(data[off+4 : off+8])
		layoutRef := binary.LittleEndian.Uint32(data[off+8 : off+12])
		first := binary.LittleEndian.Uint32(data[off+12 : off+16])
		rank := binary.LittleEndian.Uint32(data[off+16 : off+20])
		reserved := binary.LittleEndian.Uint32(data[off+20 : off+24])
		offset := binary.LittleEndian.Uint64(data[off+24 : off+32])
		size := binary.LittleEndian.Uint64(data[off+32 : off+40])
		divisors := binary.LittleEndian.Uint64(data[off+40 : off+48])
		id, ok := str(idRef)
		if !ok || reserved != 0 || rank > 16 || uint64(first)+uint64(rank) > uint64(len(shapes)) || divisors == 0 || size == 0 {
			return nil, nil, nil, false
		}
		if _, dup := index[id]; dup || offset < previousEnd || offset > limit || size > limit-offset {
			return nil, nil, nil, false
		}
		shape := shapes[first : first+rank]
		elements := uint64(1)
		for _, dim := range shape {
			if dim == 0 || elements > math.MaxUint64/dim {
				return nil, nil, nil, false
			}
			elements *= dim
		}
		item := map[string]any{"id": id, "offset": offset, "bytes": size}
		kind := "resource"
		if layoutRef != 0 {
			format, okFormat := str(fmtRef)
			layout, okLayout := str(layoutRef)
			if !okFormat || !okLayout {
				return nil, nil, nil, false
			}
			dims := make([]any, len(shape))
			for i, dim := range shape {
				dims[i] = dim
			}
			item["kind"], item["format"], item["layout"], item["shape"] = "tensor", format, layout, dims
			if divisors != 1 {
				item["divisors"] = divisors
			}
			kind = "tensor"
		} else {
			encoding, okEncoding := str(fmtRef)
			if rank != 0 || divisors != 1 || !okEncoding {
				return nil, nil, nil, false
			}
			item["kind"], item["encoding"] = "resource", encoding
		}
		index[id] = len(objects)
		objects = append(objects, item)
		infos = append(infos, ninferV4Object{id: id, kind: kind, offset: offset, bytes: size, elements: elements})
		previousEnd = offset + size
	}
	return objects, infos, index, true
}

func decodeNinferV4Parts(data []byte, objectCount int) ([]ninferV4Part, bool) {
	parts := make([]ninferV4Part, 0, len(data)/20)
	for off := 0; off < len(data); off += 20 {
		part := ninferV4Part{
			object: binary.LittleEndian.Uint32(data[off : off+4]),
			begin:  binary.LittleEndian.Uint64(data[off+4 : off+12]),
			end:    binary.LittleEndian.Uint64(data[off+12 : off+20]),
		}
		if uint64(part.object) >= uint64(objectCount) {
			return nil, false
		}
		parts = append(parts, part)
	}
	return parts, true
}

func decodeNinferV4NamedBindings(data []byte, str func(uint32) (string, bool), parts []ninferV4Part, objs []ninferV4Object, unique bool) ([]ninferV4Binding, map[string]bool, bool) {
	out := make([]ninferV4Binding, 0, len(data)/12)
	names := make(map[string]bool, len(data)/12)
	for off := 0; off < len(data); off += 12 {
		nameRef := binary.LittleEndian.Uint32(data[off : off+4])
		first := binary.LittleEndian.Uint32(data[off+4 : off+8])
		count := binary.LittleEndian.Uint32(data[off+8 : off+12])
		name, ok := str(nameRef)
		if !ok || !validNinferV4ID(name) || (unique && names[name]) {
			return nil, nil, false
		}
		names[name] = true
		value, ok := decodeNinferV4BindingValue(first, count, parts, objs)
		if !ok {
			return nil, nil, false
		}
		out = append(out, ninferV4Binding{name: name, value: value})
	}
	return out, names, true
}

func decodeNinferV4BindingValue(first, count uint32, parts []ninferV4Part, objs []ninferV4Object) (map[string]any, bool) {
	if count == 0 {
		if uint64(first) >= uint64(len(parts)) {
			return nil, false
		}
		part := parts[first]
		if part.begin != 0 || part.end != 0 || uint64(part.object) >= uint64(len(objs)) || objs[part.object].kind != "tensor" {
			return nil, false
		}
		return map[string]any{"object": objs[part.object].id}, true
	}
	if uint64(first)+uint64(count) > uint64(len(parts)) {
		return nil, false
	}
	list := make([]any, 0, count)
	for i := uint32(0); i < count; i++ {
		part := parts[uint64(first)+uint64(i)]
		if uint64(part.object) >= uint64(len(objs)) || objs[part.object].kind != "tensor" ||
			part.begin >= part.end || part.end > objs[part.object].elements {
			return nil, false
		}
		list = append(list, map[string]any{"object": objs[part.object].id, "range": []any{part.begin, part.end}})
	}
	return map[string]any{"parts": list}, true
}

func decodeNinferV4Uses(data []byte, str func(uint32) (string, bool), aux []ninferV4Binding, bindingNames map[string]bool) ([]any, bool) {
	uses := make([]any, 0, len(data)/20)
	seen := map[[2]string]bool{}
	policies := []string{"A16Only", "AllowA8", "AllowA4"}
	for off := 0; off < len(data); off += 20 {
		param, okParam := str(binary.LittleEndian.Uint32(data[off : off+4]))
		input, okInput := str(binary.LittleEndian.Uint32(data[off+4 : off+8]))
		policy := binary.LittleEndian.Uint32(data[off+8 : off+12])
		first := binary.LittleEndian.Uint32(data[off+12 : off+16])
		count := binary.LittleEndian.Uint32(data[off+16 : off+20])
		if !okParam || !okInput || !validNinferV4ID(param) || !validNinferV4ID(input) || policy > 3 ||
			!bindingNames[param] || uint64(first)+uint64(count) > uint64(len(aux)) {
			return nil, false
		}
		key := [2]string{param, input}
		if seen[key] {
			return nil, false
		}
		seen[key] = true
		use := map[string]any{"parameter": param, "input": input}
		if policy != 0 {
			use["activation_policy"] = policies[policy-1]
		}
		if count > 0 {
			auxMap := make(map[string]any, count)
			for i := uint64(first); i < uint64(first)+uint64(count); i++ {
				item := aux[i]
				if _, dup := auxMap[item.name]; dup {
					return nil, false
				}
				auxMap[item.name] = item.value
			}
			use["auxiliaries"] = auxMap
		}
		uses = append(uses, use)
	}
	return uses, true
}

func decodeNinferV4Extents(data []byte, payloadBytes int64, infos []ninferV4Object) ([]ninferExtent, bool) {
	if len(data) == 0 {
		return nil, true
	}
	type rangePair struct{ start, end uint64 }
	extents := make([]ninferExtent, 0, len(data)/32)
	ranges := make([]rangePair, 0, len(data)/32)
	var logicalEnd uint64
	for off := 0; off < len(data); off += 32 {
		extent := ninferExtent{
			logical:  binary.LittleEndian.Uint64(data[off : off+8]),
			physical: binary.LittleEndian.Uint64(data[off+8 : off+16]),
			bytes:    binary.LittleEndian.Uint64(data[off+16 : off+24]),
			block:    binary.LittleEndian.Uint32(data[off+24 : off+28]),
			stride:   binary.LittleEndian.Uint32(data[off+28 : off+32]),
		}
		if extent.logical != logicalEnd || extent.bytes == 0 || extent.bytes > math.MaxUint64-logicalEnd {
			return nil, false
		}
		logicalEnd += extent.bytes
		stored := extent.bytes
		if extent.block != 0 || extent.stride != 0 {
			if extent.block == 0 || extent.block > extent.stride || extent.stride&(extent.stride-1) != 0 ||
				extent.physical%uint64(extent.stride) != 0 {
				return nil, false
			}
			pages := (extent.bytes + uint64(extent.block) - 1) / uint64(extent.block)
			if pages > math.MaxUint64/uint64(extent.stride) {
				return nil, false
			}
			stored = pages * uint64(extent.stride)
		}
		if extent.physical > math.MaxUint64-stored {
			return nil, false
		}
		ranges = append(ranges, rangePair{extent.physical, extent.physical + stored})
		extents = append(extents, extent)
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].start < ranges[j].start })
	var end uint64
	for _, pair := range ranges {
		if pair.start < end {
			return nil, false
		}
		end = pair.end
	}
	last := infos[len(infos)-1]
	if end != uint64(payloadBytes) || logicalEnd != last.offset+last.bytes {
		return nil, false
	}
	return extents, true
}
