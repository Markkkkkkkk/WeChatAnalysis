package aiexport

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

var (
	reWxID     = regexp.MustCompile(`\bwxid_[a-zA-Z0-9_-]{4,}\b`)
	rePhoneCN  = regexp.MustCompile(`(?:\+?86[-\s]?)?1[3-9]\d{9}\b`)
	reEmail    = regexp.MustCompile(`[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}`)
	reIDCardCN = regexp.MustCompile(`\b[1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[\dXx]\b`)
	reBankCard = regexp.MustCompile(`\b\d{16,19}\b`)
)

// Anonymizer deterministically masks PII and retains a private reversible map on disk.
type Anonymizer struct {
	enabled    bool
	persons    map[string]string
	wxids      map[string]string
	phones     map[string]string
	emails     map[string]string
	idCards    map[string]string
	bankCards  map[string]string
	personSeq  int
	wxidSeq    int
	phoneSeq   int
	emailSeq   int
	idCardSeq  int
	bankSeq    int
}

func NewAnonymizer(enabled bool) *Anonymizer {
	return &Anonymizer{
		enabled:   enabled,
		persons:   make(map[string]string),
		wxids:     make(map[string]string),
		phones:    make(map[string]string),
		emails:    make(map[string]string),
		idCards:   make(map[string]string),
		bankCards: make(map[string]string),
	}
}

func (a *Anonymizer) MaskSender(name string, isSelf bool) string {
	if !a.enabled {
		return name
	}
	if isSelf {
		a.persons[name] = "[SELF]"
		return "[SELF]"
	}
	if v, ok := a.persons[name]; ok {
		return v
	}
	a.personSeq++
	tag := fmt.Sprintf("[PERSON_%d]", a.personSeq)
	a.persons[name] = tag
	return tag
}

func (a *Anonymizer) MaskText(s string) string {
	if !a.enabled || s == "" {
		return s
	}
	out := reWxID.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := a.wxids[m]; ok {
			return v
		}
		a.wxidSeq++
		tag := fmt.Sprintf("[WXID_%d]", a.wxidSeq)
		a.wxids[m] = tag
		return tag
	})
	out = reIDCardCN.ReplaceAllStringFunc(out, func(m string) string {
		if v, ok := a.idCards[m]; ok {
			return v
		}
		a.idCardSeq++
		tag := fmt.Sprintf("[ID_CARD_%d]", a.idCardSeq)
		a.idCards[m] = tag
		return tag
	})
	out = reBankCard.ReplaceAllStringFunc(out, func(m string) string {
		if v, ok := a.bankCards[m]; ok {
			return v
		}
		a.bankSeq++
		tag := fmt.Sprintf("[BANK_CARD_%d]", a.bankSeq)
		a.bankCards[m] = tag
		return tag
	})
	out = rePhoneCN.ReplaceAllStringFunc(out, func(m string) string {
		if v, ok := a.phones[m]; ok {
			return v
		}
		a.phoneSeq++
		tag := fmt.Sprintf("[PHONE_%d]", a.phoneSeq)
		a.phones[m] = tag
		return tag
	})
	out = reEmail.ReplaceAllStringFunc(out, func(m string) string {
		if v, ok := a.emails[m]; ok {
			return v
		}
		a.emailSeq++
		tag := fmt.Sprintf("[EMAIL_%d]", a.emailSeq)
		a.emails[m] = tag
		return tag
	})
	for orig, masked := range a.persons {
		if orig != "" && orig != "我" && masked != "" {
			out = strings.ReplaceAll(out, orig, masked)
		}
	}
	return out
}

func (a *Anonymizer) SaveMap(path string) error {
	if !a.enabled {
		return nil
	}
	payload := map[string]any{
		"persons":    a.persons,
		"wxids":      a.wxids,
		"phones":     a.phones,
		"emails":     a.emails,
		"id_cards":   a.idCards,
		"bank_cards": a.bankCards,
	}
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}
