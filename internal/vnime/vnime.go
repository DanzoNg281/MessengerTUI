// Package vnime implements an in-process Vietnamese Telex and VNI input engine
// that transforms keystrokes incrementally without an external IME preedit box.
package vnime

import (
	"slices"
	"strings"
	"unicode"
)

// Method selects the Vietnamese input method.
type Method int

const (
	Off Method = iota
	Telex
	VNI
)

// ParseMethod parses a config or user string into a Method.
func ParseMethod(s string) (Method, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off":
		return Off, true
	case "telex":
		return Telex, true
	case "vni":
		return VNI, true
	default:
		return Off, false
	}
}

// String returns the canonical config value ("off", "telex", or "vni").
func (m Method) String() string {
	switch m {
	case Telex:
		return "telex"
	case VNI:
		return "vni"
	default:
		return "off"
	}
}

// Label returns the short UI badge label ("EN", "TELEX", or "VNI").
func (m Method) Label() string {
	switch m {
	case Telex:
		return "TELEX"
	case VNI:
		return "VNI"
	default:
		return "EN"
	}
}

// Next cycles through Off -> Telex -> VNI -> Off.
func (m Method) Next() Method {
	switch m {
	case Off:
		return Telex
	case Telex:
		return VNI
	default:
		return Off
	}
}

// Action describes a minimal incremental edit to apply before the cursor.
type Action struct {
	Delete int
	Insert string
}

type vowelShape uint8

const (
	shapeNone vowelShape = iota
	shapeBreve
	shapeCircumflex
	shapeHorn
)

type toneMark uint8

const (
	toneNone toneMark = iota
	toneAcute
	toneGrave
	toneHook
	toneTilde
	toneDot
)

type letter struct {
	id              int
	base            rune // lowercase 'a'..'z' or '0'..'9' when literal digit in disabled VNI
	upper           bool
	shape           vowelShape
	tone            toneMark
	stroked         bool
	fromStandaloneW bool
}

type rawEntry struct {
	r        rune
	letterID int
	isTone   bool
}

var (
	lowerVowels = [12][6]rune{
		{'a', 'á', 'à', 'ả', 'ã', 'ạ'},
		{'ă', 'ắ', 'ằ', 'ẳ', 'ẵ', 'ặ'},
		{'â', 'ấ', 'ầ', 'ẩ', 'ẫ', 'ậ'},
		{'e', 'é', 'è', 'ẻ', 'ẽ', 'ẹ'},
		{'ê', 'ế', 'ề', 'ể', 'ễ', 'ệ'},
		{'i', 'í', 'ì', 'ỉ', 'ĩ', 'ị'},
		{'o', 'ó', 'ò', 'ỏ', 'õ', 'ọ'},
		{'ô', 'ố', 'ồ', 'ổ', 'ỗ', 'ộ'},
		{'ơ', 'ớ', 'ờ', 'ở', 'ỡ', 'ợ'},
		{'u', 'ú', 'ù', 'ủ', 'ũ', 'ụ'},
		{'ư', 'ứ', 'ừ', 'ử', 'ữ', 'ự'},
		{'y', 'ý', 'ỳ', 'ỷ', 'ỹ', 'ỵ'},
	}
	upperVowels = [12][6]rune{
		{'A', 'Á', 'À', 'Ả', 'Ã', 'Ạ'},
		{'Ă', 'Ắ', 'Ằ', 'Ẳ', 'Ẵ', 'Ặ'},
		{'Â', 'Ấ', 'Ầ', 'Ẩ', 'Ẫ', 'Ậ'},
		{'E', 'É', 'È', 'Ẻ', 'Ẽ', 'Ẹ'},
		{'Ê', 'Ế', 'Ề', 'Ể', 'Ễ', 'Ệ'},
		{'I', 'Í', 'Ì', 'Ỉ', 'Ĩ', 'Ị'},
		{'O', 'Ó', 'Ò', 'Ỏ', 'Õ', 'Ọ'},
		{'Ô', 'Ố', 'Ồ', 'Ổ', 'Ỗ', 'Ộ'},
		{'Ơ', 'Ớ', 'Ờ', 'Ở', 'Ỡ', 'Ợ'},
		{'U', 'Ú', 'Ù', 'Ủ', 'Ũ', 'Ụ'},
		{'Ư', 'Ứ', 'Ừ', 'Ử', 'Ữ', 'Ự'},
		{'Y', 'Ý', 'Ỳ', 'Ỷ', 'Ỹ', 'Ỵ'},
	}
)

func vowelRow(base rune, shape vowelShape) int {
	switch base {
	case 'a':
		switch shape {
		case shapeBreve:
			return 1
		case shapeCircumflex:
			return 2
		default:
			return 0
		}
	case 'e':
		if shape == shapeCircumflex {
			return 4
		}
		return 3
	case 'i':
		return 5
	case 'o':
		switch shape {
		case shapeCircumflex:
			return 7
		case shapeHorn:
			return 8
		default:
			return 6
		}
	case 'u':
		if shape == shapeHorn {
			return 10
		}
		return 9
	case 'y':
		return 11
	default:
		return -1
	}
}

func (l letter) rune() rune {
	if l.base == 'd' && l.stroked {
		if l.upper {
			return 'Đ'
		}
		return 'đ'
	}
	if row := vowelRow(l.base, l.shape); row >= 0 {
		if l.upper {
			return upperVowels[row][l.tone]
		}
		return lowerVowels[row][l.tone]
	}
	if l.upper {
		return unicode.ToUpper(l.base)
	}
	return l.base
}

func isVowelBase(r rune) bool {
	switch r {
	case 'a', 'e', 'i', 'o', 'u', 'y':
		return true
	}
	return false
}

func isASCIILetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isASCIIDigit(r rune) bool {
	return r >= '0' && r <= '9'
}

var validOnsets = map[string]bool{
	"": true, "b": true, "c": true, "ch": true, "d": true,
	"g": true, "gh": true, "gi": true, "h": true, "k": true,
	"kh": true, "l": true, "m": true, "n": true, "ng": true,
	"ngh": true, "nh": true, "p": true, "ph": true, "q": true,
	"qu": true, "r": true, "s": true, "t": true, "th": true,
	"tr": true, "v": true, "x": true,
}

var validCodas = map[string]bool{
	"": true, "c": true, "ch": true, "m": true, "n": true,
	"ng": true, "nh": true, "p": true, "t": true,
}

type syllable struct {
	onset              string
	validOnset         bool
	vowelStart         int
	vowelEnd           int
	coda               string
	validCoda          bool
	hasExtraAfterCoda  bool
}

func (s syllable) hasVowels() bool {
	return s.vowelEnd > s.vowelStart
}

func (s syllable) hasCoda() bool {
	return s.coda != ""
}

func analyze(letters []letter) syllable {
	n := len(letters)
	firstVowel := -1
	for i, l := range letters {
		if isVowelBase(l.base) {
			firstVowel = i
			break
		}
	}
	if firstVowel < 0 {
		var ob strings.Builder
		for _, l := range letters {
			ob.WriteRune(l.base)
		}
		onset := ob.String()
		return syllable{
			onset:      onset,
			validOnset: validOnsets[onset],
			vowelStart: n,
			vowelEnd:   n,
			validCoda:  true,
		}
	}

	onsetEnd := firstVowel
	if onsetEnd == 1 && firstVowel+1 < n && isVowelBase(letters[firstVowel+1].base) {
		if (letters[0].base == 'q' && !letters[0].stroked && letters[1].base == 'u') ||
			(letters[0].base == 'g' && letters[1].base == 'i') {
			onsetEnd = 2
		}
	}

	var ob strings.Builder
	for _, l := range letters[:onsetEnd] {
		ob.WriteRune(l.base)
	}
	onset := ob.String()

	vowelStart := onsetEnd
	vowelEnd := vowelStart
	for vowelEnd < n && isVowelBase(letters[vowelEnd].base) {
		vowelEnd++
	}

	codaStart := vowelEnd
	codaEnd := codaStart
	for codaEnd < n && !isVowelBase(letters[codaEnd].base) {
		codaEnd++
	}
	var cb strings.Builder
	for _, l := range letters[codaStart:codaEnd] {
		cb.WriteRune(l.base)
	}
	coda := cb.String()

	return syllable{
		onset:             onset,
		validOnset:        validOnsets[onset],
		vowelStart:        vowelStart,
		vowelEnd:          vowelEnd,
		coda:              coda,
		validCoda:         validCodas[coda],
		hasExtraAfterCoda: codaEnd < n,
	}
}

// Engine tracks the active word before the cursor and produces incremental edits.
type Engine struct {
	method     Method
	letters    []letter
	raw        []rawEntry
	nextID     int
	disabled   bool
	undoneTone bool
	undoneKey  map[rune]bool
}

// New creates a new Engine configured with method m.
func New(m Method) *Engine {
	return &Engine{
		method:    m,
		undoneKey: map[rune]bool{},
	}
}

// Method returns the active input method.
func (e *Engine) Method() Method { return e.method }

// SetMethod switches the input method and clears the active word buffer.
func (e *Engine) SetMethod(m Method) {
	e.method = m
	e.Reset()
}

// Reset clears the active word buffer (call on word boundaries, cursor moves,
// selection changes, paste, or focus switches).
func (e *Engine) Reset() {
	e.letters = e.letters[:0]
	e.raw = e.raw[:0]
	e.nextID = 0
	e.disabled = false
	e.undoneTone = false
	clear(e.undoneKey)
}

// Backspace removes the last character from the active word buffer.
func (e *Engine) Backspace() {
	if len(e.letters) == 0 {
		e.Reset()
		return
	}
	popped := e.letters[len(e.letters)-1]
	e.letters = e.letters[:len(e.letters)-1]
	if len(e.letters) == 0 {
		e.Reset()
		return
	}
	kept := e.raw[:0]
	for _, re := range e.raw {
		if re.letterID != popped.id {
			kept = append(kept, re)
		}
	}
	e.raw = kept
	e.undoneTone = false
	clear(e.undoneKey)
}

func (e *Engine) renderedRunes() []rune {
	out := make([]rune, len(e.letters))
	for i, l := range e.letters {
		out[i] = l.rune()
	}
	return out
}

func (e *Engine) rawRunes() []rune {
	out := make([]rune, len(e.raw))
	for i, re := range e.raw {
		out[i] = re.r
	}
	return out
}

func (e *Engine) appendLetter(l letter, rawRune rune) int {
	e.nextID++
	l.id = e.nextID
	e.letters = append(e.letters, l)
	e.raw = append(e.raw, rawEntry{r: rawRune, letterID: l.id})
	return l.id
}

func (e *Engine) addRawMod(rawRune rune, letterID int, isTone bool) {
	e.raw = append(e.raw, rawEntry{r: rawRune, letterID: letterID, isTone: isTone})
}

func (e *Engine) isQuU(idx int) bool {
	return idx == 1 && len(e.letters) >= 2 && e.letters[0].base == 'q' && !e.letters[0].stroked && e.letters[1].base == 'u'
}

func (e *Engine) toneTarget(sy syllable) int {
	cnt := sy.vowelEnd - sy.vowelStart
	if cnt <= 0 {
		return -1
	}
	if cnt == 1 {
		return sy.vowelStart
	}
	v := e.letters[sy.vowelStart:sy.vowelEnd]

	// Priority 1: ê or ơ always takes the tone.
	for i, l := range v {
		if (l.base == 'e' && l.shape == shapeCircumflex) || (l.base == 'o' && l.shape == shapeHorn) {
			return sy.vowelStart + i
		}
	}
	// Priority 2: ô, â, or ă takes the tone.
	for i, l := range v {
		if (l.base == 'o' && l.shape == shapeCircumflex) ||
			(l.base == 'a' && (l.shape == shapeCircumflex || l.shape == shapeBreve)) {
			return sy.vowelStart + i
		}
	}
	// Priority 3: ư (without ơ) takes the tone.
	for i, l := range v {
		if l.base == 'u' && l.shape == shapeHorn {
			return sy.vowelStart + i
		}
	}
	// 3 plain vowels -> middle vowel.
	if cnt >= 3 {
		return sy.vowelStart + 1
	}
	// 2 plain vowels with coda -> second vowel.
	if sy.hasCoda() {
		return sy.vowelStart + 1
	}
	// 2 plain vowels without coda: oa, oe, uy take V[1], others take V[0].
	b0, b1 := v[0].base, v[1].base
	if (b0 == 'o' && b1 == 'a') || (b0 == 'o' && b1 == 'e') || (b0 == 'u' && b1 == 'y') {
		return sy.vowelStart + 1
	}
	return sy.vowelStart
}

func (e *Engine) currentTone() (toneMark, int) {
	for i, l := range e.letters {
		if l.tone != toneNone {
			return l.tone, i
		}
	}
	return toneNone, -1
}

func (e *Engine) repositionTone() {
	tone, oldIdx := e.currentTone()
	if tone == toneNone {
		return
	}
	sy := analyze(e.letters)
	target := e.toneTarget(sy)
	if target < 0 || target == oldIdx {
		return
	}
	oldID := e.letters[oldIdx].id
	newID := e.letters[target].id
	e.letters[oldIdx].tone = toneNone
	e.letters[target].tone = tone
	for i := range e.raw {
		if e.raw[i].isTone && e.raw[i].letterID == oldID {
			e.raw[i].letterID = newID
		}
	}
}

func (e *Engine) applyTone(tone toneMark, rawRune rune) bool {
	if e.undoneTone {
		return false
	}
	sy := analyze(e.letters)
	if !sy.hasVowels() || !sy.validOnset || !sy.validCoda || sy.hasExtraAfterCoda {
		return false
	}
	target := e.toneTarget(sy)
	if target < 0 {
		return false
	}
	curTone, curIdx := e.currentTone()
	if curTone == tone {
		e.letters[curIdx].tone = toneNone
		e.undoneTone = true
		e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
		return true
	}
	if curIdx >= 0 {
		e.letters[curIdx].tone = toneNone
	}
	e.letters[target].tone = tone
	e.addRawMod(rawRune, e.letters[target].id, true)
	return true
}

func (e *Engine) clearTone(rawRune rune) bool {
	curTone, curIdx := e.currentTone()
	if curTone == toneNone {
		return false
	}
	e.letters[curIdx].tone = toneNone
	e.addRawMod(rawRune, e.letters[curIdx].id, true)
	return true
}

func (e *Engine) applyStroke(keyRune rune, rawRune rune) bool {
	if e.undoneKey[keyRune] || len(e.letters) == 0 || e.letters[0].base != 'd' {
		return false
	}
	sy := analyze(e.letters)
	if !sy.validOnset || !sy.validCoda || sy.hasExtraAfterCoda {
		return false
	}
	if e.letters[0].stroked {
		e.letters[0].stroked = false
		e.undoneKey[keyRune] = true
		e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
		return true
	}
	e.letters[0].stroked = true
	e.addRawMod(rawRune, e.letters[0].id, false)
	return true
}

func (e *Engine) applyCircumflex(targetBase, keyRune, rawRune rune) bool {
	if e.undoneKey[keyRune] {
		return false
	}
	sy := analyze(e.letters)
	if !sy.hasVowels() || !sy.validOnset || !sy.validCoda || sy.hasExtraAfterCoda {
		return false
	}
	idx := -1
	for i := sy.vowelStart; i < sy.vowelEnd; i++ {
		if e.letters[i].base == targetBase {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	if e.letters[idx].shape == shapeCircumflex {
		e.letters[idx].shape = shapeNone
		e.undoneKey[keyRune] = true
		e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
		e.repositionTone()
		return true
	}
	e.letters[idx].shape = shapeCircumflex
	// Switching ươ -> uô must also unhorn the preceding u.
	if targetBase == 'o' && idx > sy.vowelStart && e.letters[idx-1].base == 'u' && e.letters[idx-1].shape == shapeHorn {
		e.letters[idx-1].shape = shapeNone
	}
	e.addRawMod(rawRune, e.letters[idx].id, false)
	e.repositionTone()
	return true
}

func (e *Engine) applyBreveA(keyRune, rawRune rune) bool {
	if e.undoneKey[keyRune] {
		return false
	}
	sy := analyze(e.letters)
	if !sy.hasVowels() || !sy.validOnset || !sy.validCoda || sy.hasExtraAfterCoda {
		return false
	}
	idx := -1
	for i := sy.vowelStart; i < sy.vowelEnd; i++ {
		if e.letters[i].base == 'a' {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false
	}
	if e.letters[idx].shape == shapeBreve {
		e.letters[idx].shape = shapeNone
		e.undoneKey[keyRune] = true
		e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
		e.repositionTone()
		return true
	}
	e.letters[idx].shape = shapeBreve
	e.addRawMod(rawRune, e.letters[idx].id, false)
	e.repositionTone()
	return true
}

func (e *Engine) applyHornOrBreveW(allowStandalone, allowBreveA bool, keyRune, rawRune rune) bool {
	// Undo standalone w -> ư on immediate repeat (when unmodified by a tone).
	if allowStandalone && len(e.letters) > 0 {
		last := &e.letters[len(e.letters)-1]
		if last.fromStandaloneW && last.tone == toneNone {
			last.base = 'w'
			last.shape = shapeNone
			last.fromStandaloneW = false
			e.undoneKey[keyRune] = true
			return true
		}
	}

	if e.undoneKey[keyRune] {
		return false
	}
	sy := analyze(e.letters)
	if !sy.validOnset || !sy.validCoda || sy.hasExtraAfterCoda {
		return false
	}

	if !sy.hasVowels() {
		if !allowStandalone || sy.onset == "q" {
			return false
		}
		e.appendLetter(letter{
			base:            'u',
			upper:           unicode.IsUpper(rawRune),
			shape:           shapeHorn,
			fromStandaloneW: true,
		}, rawRune)
		return true
	}

	v := e.letters[sy.vowelStart:sy.vowelEnd]

	// Adjacent uo in nucleus (qu is already part of onset when followed by o).
	for i := 0; i+1 < len(v); i++ {
		if v[i].base == 'u' && v[i+1].base == 'o' {
			ui, oi := sy.vowelStart+i, sy.vowelStart+i+1
			if e.letters[oi].shape == shapeHorn {
				e.letters[oi].shape = shapeNone
				if e.letters[ui].shape == shapeHorn && !e.letters[ui].fromStandaloneW {
					e.letters[ui].shape = shapeNone
				}
				e.undoneKey[keyRune] = true
				e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
				e.repositionTone()
				return true
			}
			e.letters[oi].shape = shapeHorn
			hasOffGlide := i+2 < len(v) && (v[i+2].base == 'i' || v[i+2].base == 'u')
			if sy.hasCoda() || hasOffGlide {
				e.letters[ui].shape = shapeHorn
			}
			e.addRawMod(rawRune, e.letters[oi].id, false)
			e.repositionTone()
			return true
		}
	}

	// oa -> oă (never ơa).
	for i := 0; i+1 < len(v); i++ {
		if v[i].base == 'o' && v[i+1].base == 'a' {
			if !allowBreveA {
				return false
			}
			ai := sy.vowelStart + i + 1
			if e.letters[ai].shape == shapeBreve {
				e.letters[ai].shape = shapeNone
				e.undoneKey[keyRune] = true
				e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
				e.repositionTone()
				return true
			}
			e.letters[ai].shape = shapeBreve
			e.addRawMod(rawRune, e.letters[ai].id, false)
			e.repositionTone()
			return true
		}
	}

	// ua -> ưa.
	for i := 0; i+1 < len(v); i++ {
		if v[i].base == 'u' && v[i+1].base == 'a' {
			ui := sy.vowelStart + i
			if e.letters[ui].shape == shapeHorn {
				e.letters[ui].shape = shapeNone
				e.undoneKey[keyRune] = true
				e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
				e.repositionTone()
				return true
			}
			e.letters[ui].shape = shapeHorn
			e.addRawMod(rawRune, e.letters[ui].id, false)
			e.repositionTone()
			return true
		}
	}

	// Skip nonsensical plain vowel pairs like ao, au, ai, ay, eo, iu.
	if len(v) == 2 && v[0].shape == shapeNone && v[1].shape == shapeNone {
		b0, b1 := v[0].base, v[1].base
		if (b0 == 'a' && (b1 == 'o' || b1 == 'u' || b1 == 'i' || b1 == 'y')) ||
			(b0 == 'e' && b1 == 'o') ||
			(b0 == 'i' && b1 == 'u') {
			return false
		}
	}

	// Otherwise first u (not u of qu), then o, then a (if allowBreveA).
	for i := sy.vowelStart; i < sy.vowelEnd; i++ {
		if e.letters[i].base == 'u' && !e.isQuU(i) {
			if e.letters[i].shape == shapeHorn {
				e.letters[i].shape = shapeNone
				e.undoneKey[keyRune] = true
				e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
				e.repositionTone()
				return true
			}
			e.letters[i].shape = shapeHorn
			e.addRawMod(rawRune, e.letters[i].id, false)
			e.repositionTone()
			return true
		}
	}
	for i := sy.vowelStart; i < sy.vowelEnd; i++ {
		if e.letters[i].base == 'o' {
			if e.letters[i].shape == shapeHorn {
				e.letters[i].shape = shapeNone
				e.undoneKey[keyRune] = true
				e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
				e.repositionTone()
				return true
			}
			e.letters[i].shape = shapeHorn
			e.addRawMod(rawRune, e.letters[i].id, false)
			e.repositionTone()
			return true
		}
	}
	if allowBreveA {
		for i := sy.vowelStart; i < sy.vowelEnd; i++ {
			if e.letters[i].base == 'a' {
				if e.letters[i].shape == shapeBreve {
					e.letters[i].shape = shapeNone
					e.undoneKey[keyRune] = true
					e.appendLetter(letter{base: unicode.ToLower(rawRune), upper: unicode.IsUpper(rawRune)}, rawRune)
					e.repositionTone()
					return true
				}
				e.letters[i].shape = shapeBreve
				e.addRawMod(rawRune, e.letters[i].id, false)
				e.repositionTone()
				return true
			}
		}
	}
	return false
}

func (e *Engine) upgradeUOCodaOrOffGlide() {
	sy := analyze(e.letters)
	if !sy.hasVowels() || !sy.validOnset || !sy.validCoda || sy.hasExtraAfterCoda {
		return
	}
	v := e.letters[sy.vowelStart:sy.vowelEnd]
	for i := 0; i+1 < len(v); i++ {
		if v[i].base == 'u' && v[i+1].base == 'o' {
			ui, oi := sy.vowelStart+i, sy.vowelStart+i+1
			uHorn := e.letters[ui].shape == shapeHorn
			oHorn := e.letters[oi].shape == shapeHorn
			if uHorn == oHorn {
				continue
			}
			hasOffGlide := i+2 < len(v) && (v[i+2].base == 'i' || v[i+2].base == 'u')
			if sy.hasCoda() || hasOffGlide {
				e.letters[ui].shape = shapeHorn
				e.letters[oi].shape = shapeHorn
				e.repositionTone()
			}
		}
	}
}

func (e *Engine) maybeAutoRestore() {
	sy := analyze(e.letters)
	if !sy.hasVowels() {
		return
	}
	if !sy.hasExtraAfterCoda && sy.validCoda {
		return
	}
	e.disabled = true
	rendered := e.renderedRunes()
	raw := e.rawRunes()
	if slices.Equal(rendered, raw) {
		return
	}
	e.letters = make([]letter, 0, len(e.raw))
	for i := range e.raw {
		e.nextID++
		id := e.nextID
		r := e.raw[i].r
		e.raw[i].letterID = id
		e.raw[i].isTone = false
		e.letters = append(e.letters, letter{
			id:    id,
			base:  unicode.ToLower(r),
			upper: unicode.IsUpper(r),
		})
	}
}

func diffAction(oldRunes, newRunes []rune, typed rune) (Action, bool) {
	if len(newRunes) == len(oldRunes)+1 &&
		slices.Equal(oldRunes, newRunes[:len(oldRunes)]) &&
		newRunes[len(oldRunes)] == typed {
		return Action{}, false
	}
	p := 0
	for p < len(oldRunes) && p < len(newRunes) && oldRunes[p] == newRunes[p] {
		p++
	}
	return Action{
		Delete: len(oldRunes) - p,
		Insert: string(newRunes[p:]),
	}, true
}

// Feed processes a single typed rune and returns an incremental edit when the
// buffer diverges from a plain literal append.
func (e *Engine) Feed(r rune) (Action, bool) {
	if e.method == Off {
		return Action{}, false
	}
	isLetter := isASCIILetter(r)
	isDigit := isASCIIDigit(r)
	if !isLetter && !(e.method == VNI && isDigit) {
		e.Reset()
		return Action{}, false
	}
	if e.method == VNI && isDigit && len(e.letters) == 0 {
		e.Reset()
		return Action{}, false
	}

	if e.disabled {
		e.appendLetter(letter{base: unicode.ToLower(r), upper: unicode.IsUpper(r)}, r)
		return Action{}, false
	}

	oldRunes := e.renderedRunes()
	consumed := false

	switch e.method {
	case Telex:
		lo := unicode.ToLower(r)
		switch lo {
		case 's':
			consumed = e.applyTone(toneAcute, r)
		case 'f':
			consumed = e.applyTone(toneGrave, r)
		case 'r':
			consumed = e.applyTone(toneHook, r)
		case 'x':
			consumed = e.applyTone(toneTilde, r)
		case 'j':
			consumed = e.applyTone(toneDot, r)
		case 'z':
			consumed = e.clearTone(r)
		case 'd':
			consumed = e.applyStroke('d', r)
		case 'a', 'e', 'o':
			consumed = e.applyCircumflex(lo, lo, r)
		case 'w':
			consumed = e.applyHornOrBreveW(true, true, 'w', r)
		}
	case VNI:
		switch r {
		case '1':
			consumed = e.applyTone(toneAcute, r)
		case '2':
			consumed = e.applyTone(toneGrave, r)
		case '3':
			consumed = e.applyTone(toneHook, r)
		case '4':
			consumed = e.applyTone(toneTilde, r)
		case '5':
			consumed = e.applyTone(toneDot, r)
		case '0':
			consumed = e.clearTone(r)
		case '9':
			consumed = e.applyStroke('9', r)
		case '6':
			for _, b := range []rune{'a', 'e', 'o'} {
				if e.applyCircumflex(b, '6', r) {
					consumed = true
					break
				}
			}
		case '7':
			consumed = e.applyHornOrBreveW(false, false, '7', r)
		case '8':
			consumed = e.applyBreveA('8', r)
		}
		if isDigit && !consumed {
			e.appendLetter(letter{base: r}, r)
			e.disabled = true
			return Action{}, false
		}
	}

	if !consumed {
		e.appendLetter(letter{base: unicode.ToLower(r), upper: unicode.IsUpper(r)}, r)
		e.upgradeUOCodaOrOffGlide()
		e.repositionTone()
		e.maybeAutoRestore()
	}

	return diffAction(oldRunes, e.renderedRunes(), r)
}
