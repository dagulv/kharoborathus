package verification

import (
	"regexp"
	"strings"
)

// Go's \s is ASCII only, hence \p{Zs} for non-breaking spaces.
const space = "[\\s\\p{Zs}]"

var labelDoubt = regexp.MustCompile("(?i)\\b(" + hedges + "|former|tidigare|avgående|tillförordnad|acting|interim|lämnar|avgår|slutar|upphör|ersätts|byter|tillträder|tillträdande|blir|ny|nytt|incoming|resigns|leaves|replaced|until|effective|därefter|från och med|till och med|fram till)\\b")
var pastTitle = regexp.MustCompile("(?i)\\b(former|tidigare|avgående|tillförordnad|tf\\.?|stf\\.?|t\\.f\\.|acting|interim|vice|deputy)\\s+(vd|ceo)\\b")

const acting = "(?:tf|stf|t[. ]+f|fd|f[. ]+d|vice|deputy)"

// "from" and "to and including", whose dots would end the surroundings.
var dated = regexp.MustCompile("(?i)\\b(fr|t)\\.o\\.m\\.")

// Labels are accepted only in known surroundings: lists of bad ones never end.
var opener = regexp.MustCompile("(?i)(?:[.!?]|(?:^|[^\\pL\\pN])(?:kontakt|kontakta|kontaktperson|kontaktpersoner|kontaktinformation|contact|information):?)" + space + "*$")
var actingBefore = regexp.MustCompile("(?i)(?:^|[^\\pL\\pN])" + acting + "\\.?(?:" + space + "*(?:vd|ceo))?[.:]?" + space + "*$")

// What may follow a company name before its closing text.
const suffix = "(?i)^(?:" + space + "+(?:AB|Aktiebolag))?(?:" + space + "*\\((?:publ|\\d{6}-\\d{4})\\))?" + space + "*"

var actingAfter = regexp.MustCompile(suffix + "[,;(]" + space + "*" + acting + "(?:[^\\pL\\pN]|$)")

// Words that also occur in company names need a value after them.
var closer = regexp.MustCompile(suffix + "[,;]?" + space + "*(?:$|[.!?](?:" + space + "|$)" +
	"|(?:0|\\+[\\p{Zs}()-]*\\d)(?:[\\p{Zs}()-]*\\d){5}" +
	"|[^\\s@,;:]+@[\\pL\\pN-]+\\.[\\pL\\pN]" +
	"|" + contact + "(?:[^\\pL\\pN-]|$)" +
	"|För (?:ytterligare|mer) information(?:[^\\pL\\pN-]|$)" +
	"|(?:Mobil|Mobile|Web|Webb|Kontakt|Contact|Adress|Address)" + space + "*(?:[:+\\d]|\\([+0]))")

const contact = "(?:Telefon|Tel|Tfn|Phone|E-post|Epost|E-mail|Email|Om|About)"

// "Qbim Phone AB" is another company.
var otherCompany = regexp.MustCompile(suffix + "[,;]?" + space + "*" + contact + space + "+(?:AB|Aktiebolag)(?:[^\\pL\\pN]|$)")
var issueEnd = regexp.MustCompile("^" + space + "*(?:\\.|$)")

const (
	compass = "(?:Stora|Lilla|Norra|Södra|Östra|Västra|Gamla|Nya)"
	street  = "(?:\\p{Lu}\\pL*(?:gatan|gata|vägen|väg|torget|torg|gränd|allén|plan|platsen|kajen|esplanaden)" +
		"|Gatan|Gata|Vägen|Väg|Torget|Torg|Gränd|Allén|Plan|Platsen|Kajen|Esplanaden)"
	postcode = "(?:SE-)?\\d{3}" + space + "?\\d{2}"
)

// Any other word before the street may belong to another company's name.
// (?-i: is needed because suffix ignores case.
var address = regexp.MustCompile(suffix + "[,;]?" + space + "*(?-i:(?:" + compass + space + "+)?" + street +
	space + "+\\d+,?" + space + "+" + postcode + space + "+\\p{Lu}\\pL+)")

// An e-mail address, web address or phone number right before a label. The
// first digit may not follow a digit or hyphen, as in a date.
var details = regexp.MustCompile("(?i)(?:[^\\s@,;:]+@[\\pL\\pN-]+(?:\\.[\\pL\\pN-]+)+" +
	"|(?:https?://|www\\.)[^\\s\\p{Zs}]+" +
	"|(?:^|[^\\pL\\pN-])(?:0|\\+[\\p{Zs}()-]*\\d)(?:[\\p{Zs}()-]*\\d){5,})[,;.]?" + space + "*$")

const (
	marks     = "\"”“»"
	signature = "[" + marks + "](?:" + space + "*[,–—-]" + space + "*|" + space + "+)$"
)

var quotation = regexp.MustCompile("(?:^|[\\s\\p{Zs}(:–—-])[" + marks + "]([^\\s\\p{Zs}" + marks + "](?:[^" + marks + "]*[^\\s\\p{Zs}" + marks + "])?)" + signature)
var closing = regexp.MustCompile("([^\\s\\p{Zs}])" + signature)
var ceoTitle = regexp.MustCompile("(?i)\\b(?:vd|ceo|verkställande" + space + "+direktör|chief" + space + "+executive)")

// quoted reports whether before ends with a quotation of at least five words,
// and returns the text whose doubts still count. claim is the quotation if it
// names the title, since it may then deny the role.
func quoted(before string) (rest, claim string, ok bool) {
	text := ""
	if m := quotation.FindStringSubmatchIndex(before); m != nil {
		text, rest = before[m[2]:m[3]], strings.TrimRight(before[:m[2]], marks)
	} else if m := closing.FindStringSubmatchIndex(before); m != nil {
		// Without an opening mark the start is unknown, so nearby doubts count.
		rest = strings.TrimRight(before[:m[3]], ".!?")
		text = rest[strings.LastIndexAny(rest, ".!?\n")+1:]
	}
	if len(strings.Fields(text)) < 5 {
		return before, "", false
	}
	if ceoTitle.MatchString(text) {
		claim = dated.ReplaceAllString(text, "until")
	}
	return rest, claim, true
}

// label judges contact blocks and signatures, which are not sentences. It
// returns "" when the quote holds no label form.
func label(role, issuer, other, quote, body string) string {
	// Go's \b is ASCII only.
	const edge = "(?:[^\\pL\\pN]|"
	who, form := regexp.QuoteMeta(other), ""
	switch role {
	case "certified_adviser_for":
		form = "certified advis[eo]r[:\\s]\\s*" + who
	case "issuing_agent_for":
		form = who + " agerar emissionsinstitut i samband med (?:(?:den|bolagets|förestående|riktade|" + regexp.QuoteMeta(issuer) + "(?::s)?) )*[\\pL\\pN-]*emission[\\pL\\pN-]*"
	case "employed_by":
		if pastTitle.MatchString(quote) {
			return "rejected"
		}
		form = who + ", (?:vd|ceo),? " + regexp.QuoteMeta(issuer)
	default:
		return ""
	}
	re := regexp.MustCompile("(?i)" + edge + "^)(" + form + ")" + edge + "$)")
	if !re.MatchString(quote) {
		return ""
	}
	// Every occurrence must pass: denied outranks rejected, which outranks
	// ambiguous. FindAll would skip one that shares a separator.
	verdict := ""
	for from := 0; ; {
		m := re.FindStringSubmatchIndex(body[from:])
		if m == nil {
			return verdict
		}
		start, end := from+m[2], from+m[3]
		from = end
		tail := body[max(0, start-200):start]
		before, claim, signed := body[:start], "", false
		if role == "employed_by" {
			before, claim, signed = quoted(before)
		}
		before = dated.ReplaceAllString(before[max(0, len(before)-200):], "until")
		before = before[strings.LastIndexAny(before, ".!?\n")+1:]
		// An address would fill the six words after the label.
		rest := body[end:]
		at := address.FindStringIndex(rest)
		if at != nil {
			rest = rest[at[1]:]
		}
		after := dated.ReplaceAllString(rest[:min(len(rest), 200)], "until")
		if i := strings.IndexAny(after, ".!?\n"); i >= 0 {
			after = after[:i]
		}
		b, a := strings.Fields(before), strings.Fields(after)
		near := claim + " " + strings.Join(b[max(0, len(b)-8):], " ") + " " + body[start:end] + " " + strings.Join(a[:min(len(a), 6)], " ")
		if denial.MatchString(near) {
			return "denied"
		}
		known, temporary := (at != nil || closer.MatchString(body[end:])) && !otherCompany.MatchString(body[end:]), false
		switch role {
		case "certified_adviser_for":
			// Without the colon the label also occurs in sentences.
			known = known && (strings.Contains(body[start:end], ":") || opener.MatchString(tail) || details.MatchString(tail))
		case "issuing_agent_for":
			known = issueEnd.MatchString(body[end:])
		case "employed_by":
			known = known && (strings.TrimSpace(body[:start]) == "" || signed || opener.MatchString(tail))
			temporary = actingBefore.MatchString(tail) || actingAfter.MatchString(body[end:])
		}
		switch {
		case temporary || labelDoubt.MatchString(near):
			verdict = "rejected"
		case verdict == "rejected":
		case !known:
			verdict = "ambiguous"
		case verdict == "":
			verdict = "verified"
		}
	}
}
