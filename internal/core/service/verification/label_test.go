package verification

import (
	"strings"
	"testing"
)

func TestLabels(t *testing.T) {
	const (
		q       = "Qbim Aktiebolag"
		b       = "Bergs Securities AB"
		n       = "Niklas Forsberg"
		adviser = "Certified Adviser: " + b + " (559071-6675)"
		agent   = b + " agerar emissionsinstitut i samband med Företrädesemissionen"
		ceo     = n + ", VD, " + q
		english = n + ", CEO, " + q
		short   = n + ", VD, Qbim"
		ab      = short + " AB"
		partial = "Certified Adviser: Bergs Securities"
		named   = "Certified Adviser: " + b
		during  = b + " agerar emissionsinstitut i samband med "
		bare    = "Certified Adviser " + b
		vd      = n + ", VD Qbim"
		phone   = " Telefon 070"
		talk    = `"Vi är glada över det nya avtalet"`

		bodyA = `... kan agera direkt - är där vi ser att verkligt affärsvärde skapas" - Niklas Forsberg, VD, Qbim Aktiebolag För ytterligare information, vänligen kontakta: Niklas Forsberg, VD +46 (0)31 390 06 25, vd@example.com Certified Adviser: Bergs Securities AB (559071-6675) Jungfrugatan 35 SE-114 44 Stockholm, Sverige Telefon: +46 8 408 933 50 www.bergssecurities.se Om Qbim Aktiebolag Qbim är en leverantör av AI-drivna lösningar`
		bodyB = `Vi är väldigt glada över förtroendet och ser fram emot samarbetet", Niklas Forsberg, VD Qbim. För ytterligare information, vänligen kontakta: Niklas Forsberg, VD +46 (0)31 390 06 25`
		bodyC = `För ytterligare information, vänligen kontakta: Niklas Forsberg, VD +46 (0)31 390 06 25 vd@example.com Certified Adviser Bergs Securities AB Jungfrugatan 35 114 44 Stockholm Telefon: +46 8 408 933 50`
	)
	// An empty quote means the whole body.
	for _, x := range []struct{ role, issuer, other, body, quote, want string }{
		{"certified_adviser_for", q, b, "Vi kan växa. Om " + q + " Bolaget är listat på NGM. " + adviser + " Telefon 08", adviser, "verified"},
		{"issuing_agent_for", q, b, "Rådgivare " + agent + ". Övrigt", agent, "verified"},
		{"employed_by", q, n, "För mer information, kontakta: " + ceo + " Telefon: 070 Om " + q, ceo, "verified"},
		{"employed_by", q, n, ceo + " Telefon 1. Kontakt " + ceo, ceo, "verified"},
		{"employed_by", q, n, ceo + " Telefon 1. Tidigare " + ceo, ceo, "rejected"},
		{"certified_adviser_for", q, b, "Det är inte längre " + adviser, adviser, "denied"},
		{"certified_adviser_for", q, b, "Tidigare " + adviser, adviser, "rejected"},
		{"issuing_agent_for", q, b, "Bolaget avser att " + agent, agent, "rejected"},
		{"employed_by", q, n, n + ", tidigare VD, " + q, "", "rejected"},
		{"employed_by", q, n, n + ", tillförordnad VD, " + q, "", "rejected"},
		{"employed_by", q, n, n + ", vice VD, " + q, "", "rejected"},
		{"employed_by", q, n, n + ", VD, Other AB", "", "ambiguous"},
		{"certified_adviser_for", q, b, "Certified Adviser: Bergs Securities ABC", "", "ambiguous"},
		{"partners_with", q, "United Spaces", "samarbetet med United Spaces är ett viktigt första steg", "", "ambiguous"},
		{"employed_by", q, n, "Tf " + ceo, ceo, "rejected"},
		{"employed_by", q, n, "T.f. " + ceo, ceo, "rejected"},
		{"employed_by", q, n, "Deputy " + english, english, "rejected"},
		{"employed_by", "Qbim", n, n + ", VD, Qbim Invest AB Telefon 070", short, "ambiguous"},
		{"certified_adviser_for", q, "Bergs Securities", "Certified Adviser: Bergs Securities Norden AB", "Certified Adviser: Bergs Securities", "ambiguous"},
		{"employed_by", "Qbim", n, n + ", VD, Qbim AB Telefon 070", short, "verified"},
		// "inte" is only within reach of the second signature.
		{"employed_by", q, n, ceo + " " + ceo + " är inte kvar", ceo, "denied"},
		{"employed_by", "Qbim", n, short + " Norge AS Telefon 070", short, "ambiguous"},
		{"employed_by", "Qbim", n, short + " Sverige Telefon 070", short, "ambiguous"},
		{"employed_by", "Qbim", n, short + " Oy Telefon 070", short, "ambiguous"},
		{"employed_by", "Qbim", n, short + "-gruppen", short, "ambiguous"},
		{"employed_by", "Qbim AB", n, ab + ", lämnar sin tjänst", ab, "rejected"},
		{"employed_by", "Qbim AB", n, "Tillträdande: " + ab, ab, "rejected"},
		{"employed_by", "Qbim AB", n, "Tf. " + ab, ab, "rejected"},
		{"employed_by", "Qbim AB", n, "Tf VD " + ab, ab, "rejected"},
		{"employed_by", "Qbim AB", n, "F.d. " + ab, ab, "rejected"},
		{"employed_by", "Qbim AB", n, ab + " (tf)", ab, "rejected"},
		{"employed_by", "Qbim AB", n, "För mer information: " + ab + " (publ), Tel: 070", ab, "verified"},
		{"certified_adviser_for", q, "Bergs Securities", partial + " Norge AS", partial, "ambiguous"},
		{"certified_adviser_for", q, b, "Ny " + named, named, "rejected"},
		{"certified_adviser_for", q, b, named + " t.o.m. 31 maj", named, "rejected"},
		{"certified_adviser_for", q, b, "Bolaget byter " + named, named, "rejected"},
		{"issuing_agent_for", q, b, during + "Other AB:s nyemission", "", "ambiguous"},
		{"issuing_agent_for", q, b, during + "Dotterbolagets nyemission", "", "ambiguous"},
		{"issuing_agent_for", q, b, during + "Företrädesemissionen i Other AB", during + "Företrädesemissionen", "ambiguous"},
		{"issuing_agent_for", q, b, during + "den avbrutna emissionen", "", "ambiguous"},
		{"issuing_agent_for", q, b, during + "den förestående nyemissionen.", during + "den förestående nyemissionen", "verified"},
		{"employed_by", q, n, n + ", former CEO, " + q, "", "rejected"},
		{"employed_by", q, n, n + ", avgående VD, " + q, "", "rejected"},
		{"employed_by", q, n, n + ", t.f. VD, " + q, "", "rejected"},
		{"employed_by", q, n, n + ", acting CEO, " + q, "", "rejected"},
		{"employed_by", q, n, n + ", interim CEO, " + q, "", "rejected"},
		{"employed_by", q, n, n + ", deputy CEO, " + q, "", "rejected"},
		{"employed_by", "Qbim", n, short + " Mobile AB Telefon 070", short, "ambiguous"},
		{"employed_by", "Qbim", n, short + " Kontakt AB", short, "ambiguous"},
		{"certified_adviser_for", q, "Bergs", "Certified Adviser: Bergs Mobil AB", "Certified Adviser: Bergs", "ambiguous"},
		{"employed_by", "Qbim AB", n, "kontakta: " + ab + ", 070-123 45 67", ab, "verified"},
		{"employed_by", "Qbim AB", n, "Kontakta " + ab + " +46 70 123 45 67", ab, "verified"},
		{"employed_by", "Qbim AB", n, "Kontaktpersoner: " + ab + " Tfn: 070", ab, "verified"},
		{"employed_by", "Qbim AB", n, ab + " n@example.com", ab, "verified"},
		{"employed_by", "Qbim AB", n, ab + " Mobil: 070", ab, "verified"},
		{"certified_adviser_for", q, b, named + ", 08-123 45 67", named, "verified"},
		{"certified_adviser_for", q, b, named + ", info@example.com", named, "verified"},
		{"employed_by", "Qbim AB", n, "säger " + ab + ".", ab, "ambiguous"},
		{"employed_by", "Qbim AB", n, "Stf. " + ab, ab, "rejected"},
		{"issuing_agent_for", q, b, during + "nyemissionen som Other AB genomför", during + "nyemissionen", "ambiguous"},
		{"issuing_agent_for", q, b, during + "nyemissionen till Other AB", during + "nyemissionen", "ambiguous"},
		{"issuing_agent_for", q, b, during + "nyemissionen, som Other AB genomför", during + "nyemissionen", "ambiguous"},
		{"employed_by", "Qbim", n, short + " Phone AB", short, "ambiguous"},
		{"employed_by", "Qbim", n, short + " Phone Aktiebolag", short, "ambiguous"},
		{"employed_by", "Qbim", n, short + " Om AB", short, "ambiguous"},
		{"employed_by", "Qbim", n, short + " Mobile (publ)", short, "ambiguous"},
		{"employed_by", "Qbim", n, short + " 08 Invest AB", short, "ambiguous"},
		{"employed_by", "Qbim AB", n, ab + ", 08-123", ab, "ambiguous"},
		{"employed_by", "Qbim AB", n, ab + ", 08-1234", ab, "verified"},
		{"employed_by", "Qbim AB", n, ab + " Mobil (070) 123 45 67", ab, "verified"},
		{"employed_by", "Qbim AB", n, ab + " Mobil (+46) 70 123 45 67", ab, "verified"},
		{"employed_by", q, n, "Tidigare " + ceo + " Telefon 1. Bolaget säger " + ceo + ".", ceo, "rejected"},
		{"employed_by", q, n, "Bolaget säger " + ceo + ". Tidigare " + ceo + " Telefon 1", ceo, "rejected"},

		{"certified_adviser_for", q, b, bodyA, adviser, "verified"},
		{"employed_by", q, n, bodyA, "- " + ceo, "verified"},
		{"employed_by", "Qbim", n, bodyA, "- " + ceo, "verified"},
		{"employed_by", "QBIM", n, bodyA, "- " + ceo, "verified"},
		{"employed_by", "Qbim", n, bodyB, vd, "verified"},
		{"employed_by", "QBIM", n, bodyB, vd, "verified"},
		{"certified_adviser_for", "Qbim", b, bodyC, bare, "verified"},

		{"certified_adviser_for", q, b, "Tidigare " + bare + phone, bare, "rejected"},
		{"certified_adviser_for", q, b, "Det är inte längre " + bare + phone, bare, "denied"},
		{"certified_adviser_for", q, "Bergs Securities", "Certified Adviser Bergs Securities Norge AS", "Certified Adviser Bergs Securities", "ambiguous"},
		{"certified_adviser_for", q, b, "Kontakt: " + bare + phone, bare, "verified"},
		{"certified_adviser_for", q, b, "Bolaget är listat på NGM. " + bare + phone, bare, "verified"},
		{"certified_adviser_for", q, b, "Telefon: 08-123 45 67 " + bare + phone, bare, "verified"},
		{"certified_adviser_for", q, b, "Telefon: +46 (0)31 390 06 25 " + bare + phone, bare, "verified"},
		{"certified_adviser_for", q, b, "www.qbim.se " + bare + phone, bare, "verified"},
		{"certified_adviser_for", q, b, "https://qbim.se/investerare " + bare + phone, bare, "verified"},
		{"certified_adviser_for", q, b, "Other AB har " + bare + ".", bare, "ambiguous"},
		{"certified_adviser_for", q, b, "Avtalet med " + bare + ". Det har sagts upp.", bare, "ambiguous"},
		{"certified_adviser_for", q, b, "info@qbim.se Other AB har " + bare + phone, bare, "ambiguous"},
		{"certified_adviser_for", q, b, "Other AB har " + bare + ". Kontakt: " + bare + phone, bare, "ambiguous"},
		{"certified_adviser_for", q, b, "info@qbim.se Tidigare " + bare + phone, bare, "rejected"},
		// A date is not a phone number.
		{"certified_adviser_for", q, b, "Stockholm 2026-12-26 " + bare + phone, bare, "ambiguous"},

		{"certified_adviser_for", q, b, named + " Jungfrugatan 35, 11444 Stockholm", named, "verified"},
		{"certified_adviser_for", q, b, named + " Stora Nygatan 3 SE-11444 Örebro", named, "verified"},
		{"certified_adviser_for", q, b, named + " Stora Nya Gatan 3 SE-11444 Örebro", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Jungfrustigen 35 114 44 Stockholm", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Östra Hamngatan 5 411 10 Göteborg", named, "verified"},
		{"employed_by", "Qbim AB", n, "kontakta: " + ab + " Storgatan 5, 114 44 Stockholm", ab, "verified"},
		{"certified_adviser_for", q, b, named + " Jungfrugatan 35", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Jungfrugatan 35 Stockholm", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Jungfrugatan 35 114 44", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Jungfrugatan 114 44 Stockholm", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Jungfrugatan 35 1144 Stockholm", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Jungfrugatan 35 114 445 Stockholm", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Jungfrugatan 35 114 44 stockholm", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " jungfrugatan 35 114 44 Stockholm", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Nya Stora Norra Gatan 3 114 44 Stockholm", named, "ambiguous"},
		{"certified_adviser_for", q, b, named + " Jungfrugatan 35 114 44 Stockholm t.o.m. 31 maj", named, "rejected"},
		// The street belongs to another company.
		{"employed_by", "Qbim", n, short + " Norge Storgatan 5 114 44 Stockholm", short, "ambiguous"},
		{"certified_adviser_for", q, "Bergs Securities", partial + " Norge Östra Hamngatan 5 411 10 Göteborg", partial, "ambiguous"},
		{"certified_adviser_for", q, "Bergs Securities", partial + " Norge AS Jungfrugatan 35 114 44 Stockholm", partial, "ambiguous"},
		{"employed_by", "Qbim", n, short + " Invest AB Storgatan 5 114 44 Stockholm", short, "ambiguous"},

		{"employed_by", q, n, ceo + " För mer information, besök bolagets hemsida", ceo, "verified"},
		{"employed_by", "Qbim", n, short + " Norge AS För mer information", short, "ambiguous"},
		{"employed_by", "Qbim", n, short + " För Framtiden AB Telefon 070", short, "ambiguous"},

		{"employed_by", "Qbim", n, "Kontakt: " + vd + phone, vd, "verified"},
		{"employed_by", "Qbim", n, n + ", CEO Qbim" + phone, n + ", CEO Qbim", "verified"},
		{"employed_by", "Qbim", n, vd + " Norge AS" + phone, vd, "ambiguous"},
		{"employed_by", "Qbim", n, vd + " Phone AB", vd, "ambiguous"},
		{"employed_by", "Qbim", n, "säger " + vd + ".", vd, "ambiguous"},
		{"employed_by", "Qbim", n, "Tf " + vd + phone, vd, "rejected"},
		{"employed_by", "Qbim", n, "Tidigare " + vd + phone, vd, "rejected"},
		{"employed_by", "Qbim", n, vd + ", tf", vd, "rejected"},
		{"employed_by", "Qbim", n, n + ", tidigare VD Qbim", "", "rejected"},
		{"employed_by", "Qbim", n, n + ", tf VD Qbim", "", "rejected"},

		{"employed_by", "Qbim", n, talk + ", " + short + phone, short, "verified"},
		{"employed_by", "Qbim", n, talk + " " + short + phone, short, "verified"},
		{"employed_by", "Qbim", n, talk + " – " + short + phone, short, "verified"},
		{"employed_by", "Qbim", n, "”Vi är glada över det nya avtalet”, " + short + phone, short, "verified"},
		{"employed_by", "Qbim", n, `"Vi växer snabbt i Norden", ` + short + phone, short, "verified"},
		{"employed_by", "Qbim", n, `"Vi växer i Norden", ` + short + phone, short, "ambiguous"},
		{"employed_by", "Qbim", n, `"Vi ska inte sälja bolaget till någon", ` + short + phone, short, "verified"},
		{"employed_by", "Qbim", n, `"Vi ska inte stanna här. Vi är glada över det nya avtalet", ` + short + phone, short, "verified"},
		{"employed_by", "Qbim", n, `"Som VD är jag glad över det nya avtalet", ` + short + phone, short, "verified"},
		{"employed_by", "Qbim", n, "Bolaget ska växa. " + talk + ", " + short + phone, short, "verified"},
		{"employed_by", "Qbim", n, `inte "chefen", ` + short, short, "denied"},
		{"employed_by", "Qbim", n, `Enligt rykte: "Vi växer snabbt i Norden", ` + short + phone, short, "rejected"},
		{"employed_by", "Qbim", n, talk + ", inte " + short + phone, short, "denied"},
		{"employed_by", "Qbim", n, talk + ", tf " + short + phone, short, "rejected"},
		{"employed_by", "Qbim", n, talk + ", tidigare " + short + phone, short, "rejected"},
		{"employed_by", "Qbim", n, talk + ", " + short + ", tf", short, "rejected"},
		{"employed_by", "Qbim", n, talk + ", " + short + ", tidigare", short, "rejected"},
		{"employed_by", "Qbim", n, talk + ", " + short + " Norge AS" + phone, short, "ambiguous"},
		// The mark before the name opens a quotation.
		{"employed_by", "Qbim", n, `Bolaget skriver i sin senaste rapport att "` + short + phone, short, "ambiguous"},
		{"employed_by", "Qbim", n, `Det stämmer inte att bolaget leds av "` + short + phone, short, "denied"},
	} {
		quote := x.quote
		if quote == "" {
			quote = x.body
		}
		if got := Role(x.role, x.issuer, x.other, quote, x.body); got != x.want {
			t.Errorf("%s %q: got %s, want %s", x.role, x.body, got, x.want)
		}
	}
	var streets []string
	for _, s := range []string{"Stora", "Lilla", "Norra", "Södra", "Östra", "Västra", "Gamla", "Nya"} {
		streets = append(streets, s+" Hamngatan")
	}
	for _, s := range append(streets, "Storgata", "Kungsvägen", "Ringväg", "Stortorget", "Rådhustorg", "Prästgränd", "Lindallén", "Karlaplan", "Slottsplatsen", "Strandkajen", "Norra Esplanaden") {
		body := named + " " + s + " 5 114 44 Stockholm"
		if got := Role("certified_adviser_for", q, b, named, body); got != "verified" {
			t.Errorf("%q: got %s, want verified", body, got)
		}
	}
	// The doubt is not next to the label, or inside a quotation about the title.
	for _, x := range []struct{ role, other, body, quote string }{
		{"employed_by", n, "Enligt rykte: " + talk + ", " + short + phone, short},
		{"employed_by", n, "Det är inte sant: " + talk + ", " + short + phone, short},
		{"employed_by", n, `Enligt rykte sade han: "Vi växer. Vi är glada över det nya avtalet", ` + short + phone, short},
		{"employed_by", n, `Enligt rykte: "` + strings.Repeat("Vi växer ", 40) + `i Norden", ` + short + phone, short},
		{"employed_by", n, `Enligt rykte går det bra för bolaget", ` + short + phone, short},
		{"employed_by", n, `"Jag är inte längre VD i bolaget", ` + short + phone, short},
		{"employed_by", n, `"Jag är inte längre verkställande direktör i bolaget", ` + short + phone, short},
		{"employed_by", n, `"I am no longer chief executive of the company", ` + short + phone, short},
		{"employed_by", n, `"I am no longer CEO of the company", ` + short + phone, short},
		{"employed_by", n, `"Jag är inte längre VD i bolaget och önskar min efterträdare lycka till i arbetet", ` + short + phone, short},
		{"employed_by", n, `"Jag är inte längre VD. Vi är glada över det nya avtalet", ` + short + phone, short},
		{"certified_adviser_for", b, named + " Jungfrugatan 35, SE-114 44 Stockholm, Sverige t.o.m. 31 maj", named},
	} {
		if got := Role(x.role, "Qbim", x.other, x.quote, x.body); got == "verified" {
			t.Errorf("%s %q: got %s", x.role, x.body, got)
		}
	}
	// The quote cuts the name short, so the body holds no full label.
	if got := Role("certified_adviser_for", q, b, "Certified Adviser: "+b, "Certified Adviser: Bergs Securities ABC"); got == "verified" {
		t.Errorf("cut label: got %s", got)
	}
}
