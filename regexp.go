package sobek

import (
	"fmt"
	"slices"
	"sort"
	"sync"
	"unicode/utf16"

	"github.com/ad3n/regexp2/v2"

	"github.com/ad3n/sobek/unistring"
)

const (
	maxPooledRegexpInput = 4096
	minRegexpSIMDInput   = 64
)

var (
	regexpMatchCachePool  = sync.Pool{New: func() any { return new(regexp2MatchCache) }}
	regexpMatchBufferPool = sync.Pool{New: func() any { return new(regexpMatchBuffer) }}
)

type (
	regexpInput struct {
		runes  []rune
		posMap []int
	}

	regexp2MatchCache struct {
		target String
		input  regexpInput
	}

	regexp2Wrapper struct {
		checkInterrupt func()
		rx             *regexp2.Regexp
		cache          *regexp2MatchCache
	}

	regexpPattern struct {
		regexp2Wrapper                                         *regexp2Wrapper
		global, ignoreCase, multiline, dotAll, sticky, unicode bool
	}

	regexpResult struct {
		indexes []int
		groups  []string
	}

	regexpExecResult struct {
		groups   [4]string
		overflow regexpResult
		indexes  [8]int
		count    int
	}

	regexpMatchBuffer struct {
		input   regexpInput
		results []regexpResult
		indexes []int
		groups  []string
	}

	regexpObject struct {
		source String

		pattern *regexpPattern
		baseObject

		standard bool
	}
)

func (b *regexpMatchBuffer) release() {
	b.input.trim()
	if cap(b.results) > 512 {
		b.results = nil
	}

	if cap(b.indexes) > 2048 {
		b.indexes = nil
	}

	if cap(b.groups) > 64 {
		b.groups = nil
	}

	clear(b.results)
	clear(b.groups)
	b.results = b.results[:0]
	b.indexes = b.indexes[:0]
	b.groups = b.groups[:0]
	regexpMatchBufferPool.Put(b)
}

func compileRegexp2(src string, multiline, dotAll, ignoreCase, unicode bool) (*regexp2Wrapper, error) {
	var opts = regexp2.ECMAScript
	if multiline {
		opts |= regexp2.Multiline
	}
	if dotAll {
		opts |= regexp2.Singleline
	}
	if ignoreCase {
		opts |= regexp2.IgnoreCase
	}
	if unicode {
		opts |= regexp2.Unicode
	}
	regexp2Pattern, err1 := regexp2.Compile(src, opts)
	if err1 != nil {
		return nil, fmt.Errorf("Invalid regular expression (regexp2): %s (%v)", src, err1)
	}

	return &regexp2Wrapper{rx: regexp2Pattern}, nil
}

func (p *regexpPattern) findAllSubmatchIndex(s String, start, limit int, sticky bool, buf *regexpMatchBuffer) []regexpResult {
	return p.regexp2Wrapper.findAllSubmatchIndex(s, start, limit, sticky, p.unicode, buf)
}

// clone creates a copy of the regexpPattern which can be used concurrently.
func (p *regexpPattern) clone() *regexpPattern {
	ret := &regexpPattern{
		global:     p.global,
		ignoreCase: p.ignoreCase,
		multiline:  p.multiline,
		dotAll:     p.dotAll,
		sticky:     p.sticky,
		unicode:    p.unicode,
	}
	if p.regexp2Wrapper != nil {
		ret.regexp2Wrapper = p.regexp2Wrapper.clone()
	}
	return ret
}

func (input *regexpInput) trim() {
	if cap(input.runes) > maxPooledRegexpInput {
		input.runes = nil
	}

	if cap(input.posMap) > maxPooledRegexpInput+1 {
		input.posMap = nil
	}
}

func (input *regexpInput) load(ascii asciiString, utf16String unicodeString, unicode bool) {
	input.posMap = input.posMap[:0]
	if utf16String == nil {
		input.runes = slices.Grow(input.runes[:0], len(ascii))[:len(ascii)]
		dst := input.runes
		if len(ascii) >= minRegexpSIMDInput {
			n := widenRegexpASCII(dst, ascii)
			dst, ascii = dst[n:], ascii[n:]
		}

		for i := range len(ascii) {
			dst[i] = rune(ascii[i])
		}

		return
	}

	units := utf16String[1:]
	input.runes = slices.Grow(input.runes[:0], len(units))
	if !unicode {
		input.runes = input.runes[:len(units)]
		dst := input.runes
		if len(units) >= minRegexpSIMDInput {
			n := widenRegexpUTF16(dst, units)
			dst, units = dst[n:], units[n:]
		}

		for i, unit := range units {
			dst[i] = rune(unit)
		}

		return
	}

	input.posMap = slices.Grow(input.posMap, len(units)+1)
	for i := 0; i < len(units); i++ {
		unit := units[i]
		r := rune(unit)
		input.posMap = append(input.posMap, i)
		if isUTF16FirstSurrogate(unit) && i+1 < len(units) && isUTF16SecondSurrogate(units[i+1]) {
			r = utf16.DecodeRune(r, rune(units[i+1]))
			i++
		}

		input.runes = append(input.runes, r)
	}

	input.posMap = append(input.posMap, len(units))
}

func (input *regexpInput) startIndex(start int) (int, bool) {
	if len(input.posMap) == 0 {
		return start, false
	}

	mapped := sort.SearchInts(input.posMap, start)
	if mapped < len(input.posMap) && input.posMap[mapped] != start {
		return mapped - 1, true
	}

	return mapped, false
}

func (r *regexp2Wrapper) findSubmatchIndex(s String, start int, unicode bool, captures *regexpExecResult) (int, int) {
	cache := r.cache
	if cache == nil {
		cache = regexpMatchCachePool.Get().(*regexp2MatchCache)
		defer func() {
			if cache.target == nil {
				cache.input.trim()
				regexpMatchCachePool.Put(cache)
			}
		}()
	}

	if cache.target == nil || !cache.target.SameAs(s) {
		cache.target = nil
		cache.input.trim()
		a, u := devirtualizeString(s)
		cache.input.load(a, u, unicode)
		if cap(cache.input.runes) > maxPooledRegexpInput || cap(cache.input.posMap) > maxPooledRegexpInput+1 {
			defer func() {
				if cache.target == nil {
					cache.input.trim()
				}
			}()
		}
	}

	runes, posMap := cache.input.runes, cache.input.posMap
	mappedStart, splitPair := cache.input.startIndex(start)
	if splitPair {
		original := runes[mappedStart]
		_, runes[mappedStart] = utf16.EncodeRune(original)
		defer func() { runes[mappedStart] = original }()
	}

	first, end := -1, 0
	err := r.rx.FindRunesMatchesWithInterrupt(runes, mappedStart, r.checkInterrupt, func(match regexp2.MatchView) bool {
		first, end = matchRange(match, 0, posMap)
		if captures != nil {
			captures.set(match, r.rx, first, end, posMap)
		}

		return false
	})
	if err != nil {
		panic(rangeError(err.Error()))
	}

	if first < 0 {
		cache.target = nil
		cache.input.trim()
		return -1, 0
	}

	cache.target = s
	if r.cache == nil {
		r.cache = cache
	}

	return first, end
}

func matchRange(match regexp2.MatchView, group int, posMap []int) (int, int) {
	start, length, ok := match.GroupRange(group)
	if !ok {
		return -1, 0
	}

	end := start + length
	if len(posMap) != 0 {
		return posMap[start], posMap[end]
	}

	return start, end
}

func (c *regexpExecResult) set(match regexp2.MatchView, rx *regexp2.Regexp, first, end int, posMap []int) {
	c.count = match.GroupCount()
	indexes, groups := c.indexes[:], c.groups[:]
	if c.count > len(groups) {
		c.overflow = regexpResult{indexes: make([]int, c.count*2), groups: make([]string, c.count)}
		indexes, groups = c.overflow.indexes, c.overflow.groups
	}

	indexes[0], indexes[1] = first, end
	for i := 1; i < c.count; i++ {
		indexes[2*i], indexes[2*i+1] = matchRange(match, i, posMap)
		groups[i] = rx.GroupNameFromNumber(i)
	}
}

func (c *regexpExecResult) result() regexpResult {
	if c.count > len(c.groups) {
		return c.overflow
	}

	return regexpResult{indexes: c.indexes[:c.count*2], groups: c.groups[:c.count]}
}

func (r *regexp2Wrapper) findAllSubmatchIndex(s String, start, limit int, sticky, fullUnicode bool, buf *regexpMatchBuffer) []regexpResult {
	a, u := devirtualizeString(s)
	fullUnicode = fullUnicode && u != nil
	input := &buf.input
	if cache := r.cache; fullUnicode && cache != nil && cache.target != nil && cache.target.SameAs(s) {
		input = &cache.input
	} else {
		input.load(a, u, fullUnicode)
	}

	runes, posMap := input.runes, input.posMap
	mappedStart, splitPair := input.startIndex(start)
	if splitPair {
		original := runes[mappedStart]
		_, runes[mappedStart] = utf16.EncodeRune(original)
		defer func() { runes[mappedStart] = original }()
	}

	if limit < 0 {
		limit = s.Length() + 1
	}

	err := r.rx.FindRunesMatchesWithInterrupt(runes, mappedStart, r.checkInterrupt, func(match regexp2.MatchView) bool {
		first, end := matchRange(match, 0, posMap)
		if sticky {
			if first != start {
				return false
			}

			start = end
			if first == end {
				start = advanceStringIndex(s, end, fullUnicode)
			}
		}

		groupCount := match.GroupCount()
		if groupCount > 1 && len(buf.groups) == 0 {
			buf.groups = append(buf.groups, "")
			for i := 1; i < groupCount; i++ {
				buf.groups = append(buf.groups, r.rx.GroupNameFromNumber(i))
			}
		}

		base := len(buf.indexes)
		buf.indexes = append(buf.indexes, first, end)
		for i := 1; i < groupCount; i++ {
			lo, hi := matchRange(match, i, posMap)
			buf.indexes = append(buf.indexes, lo, hi)
		}

		buf.results = append(buf.results, regexpResult{
			indexes: buf.indexes[base:len(buf.indexes):len(buf.indexes)],
			groups:  buf.groups,
		})
		limit--
		return limit > 0
	})
	if err != nil {
		panic(rangeError(err.Error()))
	}

	return buf.results
}

func (r *regexp2Wrapper) clone() *regexp2Wrapper {
	return &regexp2Wrapper{
		rx: r.rx,
	}
}

func (r *Runtime) createRegexpGroupsObj(valueArray []Value, groupNames []string) *Object {
	var groups *baseObject
	for index := 1; index < len(valueArray); index++ {
		if index < len(groupNames) {
			name := groupNames[index]
			if name == "" {
				continue
			} else if groups == nil {
				groups = r.newBaseObject(nil, classObject)
			}
			groups.setOwnStr(unistring.NewFromString(name), valueArray[index], false)
		}
	}
	if groups != nil {
		return groups.val
	}
	return nil
}

func createRegexpGroupsMap(result regexpResult) (groups map[unistring.String]int) {
	if len(result.groups) > 0 {
		groups = make(map[unistring.String]int)
		for i := 1; i < len(result.groups); i++ {
			if group := result.groups[i]; group != "" {
				idx := i * 2
				if idx < len(result.indexes)-1 {
					groups[unistring.NewFromString(group)] = idx
				}
			}
		}
	}
	return
}

func (r *regexpObject) execResultToArray(target String, result regexpResult) Value {
	captureCount := len(result.indexes) >> 1
	valueArray := make([]Value, captureCount)
	matchIndex := result.indexes[0]
	valueArray[0] = target.Substring(result.indexes[0], result.indexes[1])
	lowerBound := 0
	for index := 1; index < captureCount; index++ {
		offset := index << 1
		if result.indexes[offset] >= 0 && result.indexes[offset+1] >= lowerBound {
			valueArray[index] = target.Substring(result.indexes[offset], result.indexes[offset+1])
			lowerBound = result.indexes[offset]
		} else {
			valueArray[index] = _undefined
		}
	}
	match := r.val.runtime.newArrayValues(valueArray)
	match.self.setOwnStr("input", target, false)
	match.self.setOwnStr("index", intToValue(int64(matchIndex)), false)

	groups := r.val.runtime.createRegexpGroupsObj(valueArray, result.groups)

	var groupsVal Value
	if groups != nil {
		groupsVal = groups
	} else {
		groupsVal = _undefined
	}
	match.self.defineOwnPropertyStr("groups", PropertyDescriptor{
		Value:        groupsVal,
		Writable:     FLAG_TRUE,
		Configurable: FLAG_TRUE,
		Enumerable:   FLAG_TRUE,
	}, false)

	return match
}

func (r *regexpObject) getLastIndex() int64 {
	lastIndex := toLength(r.getStr("lastIndex", nil))
	if !r.pattern.global && !r.pattern.sticky {
		return 0
	}
	return lastIndex
}

func (r *regexpObject) execRegexp(target String, captures *regexpExecResult) int {
	index := r.getLastIndex()
	start, end := -1, 0
	if index >= 0 && index <= int64(target.Length()) {
		start, end = r.pattern.regexp2Wrapper.findSubmatchIndex(target, int(index), r.pattern.unicode, captures)
		if r.pattern.sticky && int64(start) != index {
			start, end = -1, 0
		}
	}

	if r.pattern.global || r.pattern.sticky {
		r.setOwnStr("lastIndex", intToValue(int64(end)), true)
	}

	return start
}

func (r *regexpObject) exec(target String) Value {
	var result regexpExecResult
	if r.execRegexp(target, &result) < 0 {
		return _null
	}

	return r.execResultToArray(target, result.result())
}

func (r *regexpObject) test(target String) bool {
	return r.execRegexp(target, nil) >= 0
}

func (r *regexpObject) clone() *regexpObject {
	r1 := r.val.runtime.newRegexpObject(r.prototype)
	r1.source = r.source
	r1.pattern = r.pattern

	return r1
}

func (r *regexpObject) init() {
	r.baseObject.init()
	r.standard = true
	r._putProp("lastIndex", intToValue(0), true, false, false)
}

func (r *regexpObject) setProto(proto *Object, throw bool) bool {
	res := r.baseObject.setProto(proto, throw)
	if res {
		r.standard = false
	}
	return res
}

func (r *regexpObject) defineOwnPropertyStr(name unistring.String, desc PropertyDescriptor, throw bool) bool {
	res := r.baseObject.defineOwnPropertyStr(name, desc, throw)
	if res {
		r.standard = false
	}
	return res
}

func (r *regexpObject) defineOwnPropertySym(name *Symbol, desc PropertyDescriptor, throw bool) bool {
	res := r.baseObject.defineOwnPropertySym(name, desc, throw)
	if res && r.standard {
		switch name {
		case SymMatch, SymMatchAll, SymSearch, SymSplit, SymReplace:
			r.standard = false
		}
	}
	return res
}

func (r *regexpObject) deleteStr(name unistring.String, throw bool) bool {
	res := r.baseObject.deleteStr(name, throw)
	if res {
		r.standard = false
	}
	return res
}

func (r *regexpObject) setOwnStr(name unistring.String, value Value, throw bool) bool {
	res := r.baseObject.setOwnStr(name, value, throw)
	if res && r.standard && name == "exec" {
		r.standard = false
	}
	return res
}

func (r *regexpObject) setOwnSym(name *Symbol, value Value, throw bool) bool {
	res := r.baseObject.setOwnSym(name, value, throw)
	if res && r.standard {
		switch name {
		case SymMatch, SymMatchAll, SymSearch, SymSplit, SymReplace:
			r.standard = false
		}
	}
	return res
}
