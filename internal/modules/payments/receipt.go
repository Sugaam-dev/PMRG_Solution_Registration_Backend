package payments

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
	"github.com/signintech/gopdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

//go:embed assets/logo.png
var companyLogoPNG []byte

var istZone = time.FixedZone("IST", 5*3600+30*60)

const (
	companyLegalName = "PMRG Solution LLP"
	companyTagline   = "Innovate to Elevate"
	companyEmail     = "support@pmrgsolution.com"
	companyPhone     = "+91 77220 17100"
	companyWebsite   = "www.pmrgsolution.com"
	companyAddress   = "E2-103, Sr No-296, Revell Orchid, Porwal Pune City, Pune-411047, India"
)

type receiptData struct {
	Core              db.PaymentReceiptRow
	BaseAmountPaise   int64
	GstRateBps        int32
	GstAmountPaise    int64
	CandidateEmail    string
	CandidatePhone    string
	InternCode        string
	College           string
	City              string
	ProgrammeCode     string
	CohortName        string
	CohortCode        string
	DurationMonths    int16
	Tracks            string
	ReservationStatus string
	Provider          string
	ProviderOrderID   string
	VerifiedAt        *time.Time
}

func loadReceiptDetails(ctx context.Context, pool *pgxpool.Pool, core db.PaymentReceiptRow) receiptData {
	d := receiptData{Core: core}
	if pool == nil {
		return d
	}
	var verifiedAt *time.Time
	_ = pool.QueryRow(ctx, `
		SELECT coalesce(b.base_amount_paise, b.amount_paise),
		       coalesce(b.gst_rate_bps, 0),
		       coalesce(b.gst_amount_paise, 0),
		       coalesce(u.primary_email, ''),
		       coalesce(u.phone, ''),
		       coalesce(sp.intern_code, ''),
		       coalesce(sp.college, ''),
		       coalesce(sp.city, ''),
		       coalesce(p.code, ''),
		       coalesce(c.name, ''),
		       coalesce(c.code, ''),
		       coalesce(c.duration_months, 0),
		       coalesce(sr.status, ''),
		       coalesce(o.provider, ''),
		       coalesce(o.provider_order_id, ''),
		       a.verified_at,
		       coalesce((
		           SELECT string_agg(t.short_title, ', ' ORDER BY et.is_primary DESC, t.display_order, t.short_title)
		           FROM pmrg.enrollment_tracks et
		           JOIN pmrg.tracks t ON t.id = et.track_id
		           WHERE et.enrollment_id = e.id
		       ), '')
		FROM pmrg.payment_receipts r
		JOIN pmrg.payment_attempts a ON a.id = r.attempt_id
		JOIN pmrg.payment_orders o ON o.id = a.order_id
		JOIN pmrg.payment_obligations b ON b.id = o.obligation_id
		JOIN pmrg.enrollments e ON e.id = b.enrollment_id
		JOIN pmrg.student_profiles sp ON sp.id = e.student_id
		JOIN pmrg.app_users u ON u.id = sp.user_id
		JOIN pmrg.cohorts c ON c.id = e.cohort_id
		JOIN pmrg.programmes p ON p.id = c.programme_id
		LEFT JOIN pmrg.cohort_seat_reservations sr ON sr.id = b.reservation_id
		WHERE r.id = $1`, core.ID).Scan(
		&d.BaseAmountPaise,
		&d.GstRateBps,
		&d.GstAmountPaise,
		&d.CandidateEmail,
		&d.CandidatePhone,
		&d.InternCode,
		&d.College,
		&d.City,
		&d.ProgrammeCode,
		&d.CohortName,
		&d.CohortCode,
		&d.DurationMonths,
		&d.ReservationStatus,
		&d.Provider,
		&d.ProviderOrderID,
		&verifiedAt,
		&d.Tracks,
	)
	d.VerifiedAt = verifiedAt
	return d
}

func receiptPDF(r db.PaymentReceiptRow) ([]byte, error) {
	return buildReceiptPDF(receiptData{Core: r})
}

func buildReceiptPDF(d receiptData) ([]byte, error) {
	r := d.Core
	var pdf gopdf.GoPdf
	pdf.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4})
	pdf.SetMargins(0, 0, 0, 0)
	pdf.AddPage()

	if err := pdf.AddTTFFontData("GoRegular", goregular.TTF); err != nil {
		return nil, err
	}
	if err := pdf.AddTTFFontData("GoBold", gobold.TTF); err != nil {
		return nil, err
	}
	if err := pdf.AddTTFFontData("GoMono", gomono.TTF); err != nil {
		return nil, err
	}

	const (
		pageW  = 595.28
		leftX  = 40.0
		rightX = pageW - 40.0
		fullW  = rightX - leftX
	)

	// Top brand ribbon
	fillRect(&pdf, 0, 0, pageW, 8, 10, 19, 42)      // #0A132A deep navy
	fillRect(&pdf, 0, 8, pageW, 2.5, 0, 119, 230)   // #0077E6 brand blue

	// Company logo
	if len(companyLogoPNG) > 0 {
		holder, err := gopdf.ImageHolderByBytes(companyLogoPNG)
		if err != nil {
			return nil, err
		}
		if err := pdf.ImageByHolder(holder, leftX, 20, &gopdf.Rect{W: 135, H: 60}); err != nil {
			return nil, err
		}
	}

	// Header right title & verified pill
	if err := drawAligned(&pdf, "GoBold", 18, 10, 19, 42, 305, 22, 250, 22, "PAYMENT RECEIPT", gopdf.Right); err != nil {
		return nil, err
	}
	if err := drawAligned(&pdf, "GoRegular", 9.5, 71, 85, 105, 305, 44, 250, 14, "Official Admission Fee Receipt", gopdf.Right); err != nil {
		return nil, err
	}

	// Green status pill
	boxRect(&pdf, 435, 62, 120, 19, 236, 253, 245, 5, 150, 105, 0.9)
	if err := drawAligned(&pdf, "GoBold", 8.5, 4, 120, 87, 435, 65.5, 120, 14, "PAID & VERIFIED", gopdf.Center); err != nil {
		return nil, err
	}

	// Issuer & contact strip
	strokeLine(&pdf, leftX, 90, rightX, 90, 226, 232, 240, 0.8)
	issuerLabel := cleanText(r.Issuer)
	if issuerLabel == "" || strings.EqualFold(issuerLabel, "PMRG Solution") {
		issuerLabel = companyLegalName + " (" + companyTagline + ")"
	}
	contactLine := fmt.Sprintf("%s  |  %s  |  %s  |  %s", issuerLabel, companyEmail, companyPhone, companyWebsite)
	if err := drawTextAt(&pdf, "GoRegular", 7.8, 71, 85, 105, leftX, 103, contactLine, fullW); err != nil {
		return nil, err
	}
	strokeLine(&pdf, leftX, 112, rightX, 112, 226, 232, 240, 0.8)

	// Summary Highlight Strip
	boxRect(&pdf, leftX, 124, fullW, 56, 248, 250, 252, 203, 213, 225, 0.9)
	strokeLine(&pdf, 228, 132, 228, 172, 203, 213, 225, 0.7)
	strokeLine(&pdf, 386, 132, 386, 172, 203, 213, 225, 0.7)

	receiptUUID := uid(r.ID)
	shortCode := "PMRG-RCP-" + strings.ToUpper(strings.ReplaceAll(receiptUUID, "-", "")[:8])
	paidTime := r.CompletedAt.Time
	if paidTime.IsZero() {
		paidTime = r.CreatedAt.Time
	}

	if err := drawTextAt(&pdf, "GoBold", 7.5, 100, 116, 139, leftX+12, 139, "RECEIPT NUMBER", 0); err != nil {
		return nil, err
	}
	if err := drawTextAt(&pdf, "GoBold", 11, 10, 19, 42, leftX+12, 155, shortCode, 0); err != nil {
		return nil, err
	}
	if err := drawTextAt(&pdf, "GoMono", 6.8, 71, 85, 105, leftX+12, 169, receiptUUID, 0); err != nil {
		return nil, err
	}

	if err := drawTextAt(&pdf, "GoBold", 7.5, 100, 116, 139, 240, 139, "PAYMENT DATE", 0); err != nil {
		return nil, err
	}
	if err := drawTextAt(&pdf, "GoBold", 10.5, 10, 19, 42, 240, 155, formatDateIST(paidTime), 0); err != nil {
		return nil, err
	}
	if err := drawTextAt(&pdf, "GoRegular", 8.2, 71, 85, 105, 240, 169, formatTimeIST(paidTime), 0); err != nil {
		return nil, err
	}

	formattedAmount := formatCurrency(r.Currency, r.AmountPaise)
	if err := drawTextAt(&pdf, "GoBold", 7.5, 100, 116, 139, 398, 139, "AMOUNT PAID", 0); err != nil {
		return nil, err
	}
	if err := drawTextAt(&pdf, "GoBold", 13.5, 0, 82, 204, 398, 156, formattedAmount, 0); err != nil {
		return nil, err
	}
	if err := drawTextAt(&pdf, "GoBold", 8, 4, 120, 87, 398, 169, "Verified Full Settlement", 0); err != nil {
		return nil, err
	}

	// Two-Column Info Cards
	const cardY = 194.0
	const cardH = 148.0
	const colW = 250.0
	const rightColX = leftX + colW + 15.28

	drawCard(&pdf, leftX, cardY, colW, cardH, "CANDIDATE DETAILS")
	candidateLocation := joinNonEmpty(", ", d.College, d.City)
	leftRows := []kvRow{
		{label: "Name", value: fallbackDash(r.CandidateName)},
		{label: "Intern ID", value: fallbackDash(d.InternCode)},
		{label: "Email", value: fallbackDash(d.CandidateEmail)},
		{label: "Phone", value: fallbackDash(d.CandidatePhone)},
		{label: "Institution", value: fallbackDash(candidateLocation)},
		{label: "Enrollment ID", value: uid(r.EnrollmentID), mono: true},
	}
	if err := drawKeyValueList(&pdf, leftX+12, cardY+34, 68, colW-80, 17.5, leftRows); err != nil {
		return nil, err
	}

	drawCard(&pdf, rightColX, cardY, colW, cardH, "PROGRAMME & ADMISSION DETAILS")
	durationLabel := "-"
	if d.DurationMonths > 0 {
		durationLabel = fmt.Sprintf("%d Months", d.DurationMonths)
	}
	seatLabel := "Confirmed"
	if d.ReservationStatus != "" {
		seatLabel = strings.ToUpper(d.ReservationStatus[:1]) + strings.ToLower(d.ReservationStatus[1:])
	}
	batchLabel := fallbackDash(d.CohortName)
	if d.CohortCode != "" && d.CohortName != "" {
		batchLabel = d.CohortName + " (" + d.CohortCode + ")"
	}
	rightRows := []kvRow{
		{label: "Programme", value: fallbackDash(r.ProgrammeName)},
		{label: "Batch", value: batchLabel},
		{label: "Track(s)", value: fallbackDash(d.Tracks)},
		{label: "Duration", value: durationLabel},
		{label: "Seat Status", value: seatLabel},
		{label: "Payment Type", value: "Installment 1 (Months 1-3)"},
	}
	if err := drawKeyValueList(&pdf, rightColX+12, cardY+34, 68, colW-80, 17.5, rightRows); err != nil {
		return nil, err
	}

	// Fee Breakdown Table
	const tblY = 358.0
	fillRect(&pdf, leftX, tblY, fullW, 24, 10, 19, 42)
	if err := drawTextAt(&pdf, "GoBold", 8.5, 255, 255, 255, leftX+12, tblY+15.5, "DESCRIPTION", 0); err != nil {
		return nil, err
	}
	if err := drawTextAt(&pdf, "GoBold", 8.5, 255, 255, 255, leftX+258, tblY+15.5, "BATCH / REF", 0); err != nil {
		return nil, err
	}
	if err := drawTextAt(&pdf, "GoBold", 8.5, 255, 255, 255, leftX+368, tblY+15.5, "STATUS", 0); err != nil {
		return nil, err
	}
	if err := drawAligned(&pdf, "GoBold", 8.5, 255, 255, 255, leftX+420, tblY+8.5, 84, 14, "AMOUNT", gopdf.Right); err != nil {
		return nil, err
	}

	const rowY = tblY + 24
	hasGST := d.GstRateBps > 0 || d.GstAmountPaise > 0
	basePaise := d.BaseAmountPaise
	if basePaise <= 0 {
		basePaise = r.AmountPaise - d.GstAmountPaise
		if basePaise < 0 {
			basePaise = r.AmountPaise
		}
	}
	row1Amount := formattedAmount
	rowH := 44.0
	if hasGST {
		rowH = 38.0
		row1Amount = formatCurrency(r.Currency, basePaise)
	}
	boxRect(&pdf, leftX, rowY, fullW, rowH, 255, 255, 255, 203, 213, 225, 0.8)
	itemTitle := cleanText(r.ProgrammeName)
	if err := drawTextAt(&pdf, "GoBold", 8.8, 15, 23, 42, leftX+12, rowY+15, itemTitle, 236); err != nil {
		return nil, err
	}
	itemSub := "Installment 1 (Months 1-3) - Admission Fee"
	if d.CohortName != "" {
		itemSub = "Installment 1 (Months 1-3)  |  " + d.CohortName
	}
	if err := drawTextAt(&pdf, "GoRegular", 8.0, 71, 85, 105, leftX+12, rowY+29, itemSub, 236); err != nil {
		return nil, err
	}
	refCol := fallbackDash(d.CohortCode)
	if refCol == "-" {
		refCol = fallbackDash(d.ProgrammeCode)
	}
	if err := drawTextAt(&pdf, "GoMono", 8.2, 51, 65, 85, leftX+258, rowY+22, refCol, 98); err != nil {
		return nil, err
	}
	if err := drawTextAt(&pdf, "GoBold", 8.8, 4, 120, 87, leftX+368, rowY+22, "Verified", 0); err != nil {
		return nil, err
	}
	if err := drawAligned(&pdf, "GoBold", 9.8, 15, 23, 42, leftX+410, rowY+(rowH-16)/2, 94, 16, row1Amount, gopdf.Right); err != nil {
		return nil, err
	}

	totY := rowY + rowH
	if hasGST {
		const gstH = 26.0
		boxRect(&pdf, leftX, totY, fullW, gstH, 248, 250, 252, 203, 213, 225, 0.8)
		gstPct := fmt.Sprintf("%.2f%%", float64(d.GstRateBps)/100.0)
		if d.GstRateBps%100 == 0 {
			gstPct = fmt.Sprintf("%d%%", d.GstRateBps/100)
		}
		if err := drawTextAt(&pdf, "GoRegular", 8.4, 51, 65, 85, leftX+12, totY+16.5, fmt.Sprintf("GST (%s) - Goods & Services Tax", gstPct), 236); err != nil {
			return nil, err
		}
		if err := drawTextAt(&pdf, "GoMono", 8.0, 100, 116, 139, leftX+258, totY+16.5, "GST-"+gstPct, 98); err != nil {
			return nil, err
		}
		if err := drawTextAt(&pdf, "GoRegular", 8.2, 51, 65, 85, leftX+368, totY+16.5, "Applied", 0); err != nil {
			return nil, err
		}
		if err := drawAligned(&pdf, "GoBold", 9.2, 15, 23, 42, leftX+410, totY+5, 94, 16, formatCurrency(r.Currency, d.GstAmountPaise), gopdf.Right); err != nil {
			return nil, err
		}
		totY += gstH
	}

	// Total & Amount in Words Band
	const totH = 42.0
	boxRect(&pdf, leftX, totY, fullW, totH, 239, 246, 255, 191, 219, 254, 0.8)
	if err := drawTextAt(&pdf, "GoBold", 7.8, 71, 85, 105, leftX+12, totY+15, "AMOUNT IN WORDS", 0); err != nil {
		return nil, err
	}
	words := amountInWords(r.Currency, r.AmountPaise)
	if err := drawTextAt(&pdf, "GoRegular", 8.4, 15, 23, 42, leftX+12, totY+30, words, 325); err != nil {
		return nil, err
	}
	totalHeading := "TOTAL AMOUNT PAID"
	if hasGST {
		totalHeading = "TOTAL PAID (INCL. GST)"
	}
	if err := drawAligned(&pdf, "GoBold", 8, 71, 85, 105, leftX+355, totY+8, 149, 12, totalHeading, gopdf.Right); err != nil {
		return nil, err
	}
	if err := drawAligned(&pdf, "GoBold", 12.5, 10, 19, 42, leftX+355, totY+22, 149, 16, formattedAmount, gopdf.Right); err != nil {
		return nil, err
	}

	// Transaction & Gateway Verification Details
	txY := totY + totH + 16
	drawCard(&pdf, leftX, txY, fullW, 126, "TRANSACTION & GATEWAY VERIFICATION")

	verifiedTime := paidTime
	if d.VerifiedAt != nil && !d.VerifiedAt.IsZero() {
		verifiedTime = *d.VerifiedAt
	}
	issuedTime := r.CreatedAt.Time
	if issuedTime.IsZero() {
		issuedTime = verifiedTime
	}

	txLeft := []kvRow{
		{label: "Gateway", value: formatProvider(d.Provider)},
		{label: "Payment Ref", value: fallbackDash(r.ProviderPaymentID), mono: true},
		{label: "Gateway Order", value: fallbackDash(d.ProviderOrderID), mono: true},
		{label: "Verification", value: "Signature & Amount Verified"},
	}
	if err := drawKeyValueList(&pdf, leftX+12, txY+36, 76, 168, 21, txLeft); err != nil {
		return nil, err
	}

	txRight := []kvRow{
		{label: "Merchant Order", value: uid(r.MerchantOrderID), mono: true},
		{label: "Completed At", value: formatFullIST(paidTime)},
		{label: "Verified At", value: formatFullIST(verifiedTime)},
		{label: "Receipt Issued", value: formatFullIST(issuedTime)},
	}
	if err := drawKeyValueList(&pdf, leftX+262, txY+36, 72, 172, 21, txRight); err != nil {
		return nil, err
	}

	// Notes & Terms Box
	noteY := txY + 126 + 14
	boxRect(&pdf, leftX, noteY, fullW, 70, 248, 250, 252, 226, 232, 240, 0.8)
	if err := drawTextAt(&pdf, "GoBold", 8.5, 10, 19, 42, leftX+12, noteY+17, "IMPORTANT INFORMATION", 0); err != nil {
		return nil, err
	}
	notes := []string{
		"1. This receipt confirms Installment 1 (Months 1-3) admission fee settlement for your reserved seat.",
		"2. Keep this receipt for your records. Quote Receipt No. " + shortCode + " or Payment Ref for any support query.",
		"3. Billing support: " + companyEmail + "  |  " + companyPhone + "  |  Portal: " + companyWebsite + "/payments",
	}
	ny := noteY + 33
	for _, n := range notes {
		if err := drawTextAt(&pdf, "GoRegular", 7.6, 71, 85, 105, leftX+12, ny, n, fullW-24); err != nil {
			return nil, err
		}
		ny += 14
	}

	// Official Footer
	strokeLine(&pdf, leftX, 768, rightX, 768, 203, 213, 225, 0.8)
	if err := drawAligned(&pdf, "GoBold", 8, 51, 65, 85, leftX, 777, fullW, 12,
		companyLegalName+"  |  Registered Office: "+companyAddress, gopdf.Center); err != nil {
		return nil, err
	}
	if err := drawAligned(&pdf, "GoRegular", 7.6, 100, 116, 139, leftX, 791, fullW, 12,
		"This is a computer-generated official receipt and does not require a physical signature.  |  https://"+companyWebsite, gopdf.Center); err != nil {
		return nil, err
	}

	var out bytes.Buffer
	if _, err := pdf.WriteTo(&out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func fillRect(pdf *gopdf.GoPdf, x, y, w, h float64, r, g, b uint8) {
	pdf.SetFillColor(r, g, b)
	pdf.RectFromUpperLeftWithStyle(x, y, w, h, "F")
}

func boxRect(pdf *gopdf.GoPdf, x, y, w, h float64, fr, fg, fb, sr, sg, sb uint8, lw float64) {
	pdf.SetFillColor(fr, fg, fb)
	pdf.SetStrokeColor(sr, sg, sb)
	pdf.SetLineWidth(lw)
	pdf.RectFromUpperLeftWithStyle(x, y, w, h, "FD")
}

func strokeLine(pdf *gopdf.GoPdf, x1, y1, x2, y2 float64, r, g, b uint8, lw float64) {
	pdf.SetStrokeColor(r, g, b)
	pdf.SetLineWidth(lw)
	pdf.Line(x1, y1, x2, y2)
}

type kvRow struct {
	label string
	value string
	mono  bool
}

func drawCard(pdf *gopdf.GoPdf, x, y, w, h float64, title string) {
	boxRect(pdf, x, y, w, h, 255, 255, 255, 203, 213, 225, 0.8)
	fillRect(pdf, x+0.5, y+0.5, w-1, 22, 241, 245, 249)
	strokeLine(pdf, x, y+22.5, x+w, y+22.5, 203, 213, 225, 0.7)
	_ = drawTextAt(pdf, "GoBold", 8, 10, 19, 42, x+12, y+15, title, 0)
}

func drawTextAt(pdf *gopdf.GoPdf, font string, size float64, r, g, b uint8, x, y float64, text string, maxW float64) error {
	if err := pdf.SetFont(font, "", size); err != nil {
		return err
	}
	if maxW > 0 {
		text = truncateToFit(pdf, text, maxW)
	} else {
		text = cleanText(text)
	}
	pdf.SetTextColor(r, g, b)
	pdf.SetXY(x, y)
	return pdf.Text(text)
}

func drawAligned(pdf *gopdf.GoPdf, font string, size float64, r, g, b uint8, x, y, w, h float64, text string, align int) error {
	if err := pdf.SetFont(font, "", size); err != nil {
		return err
	}
	pdf.SetTextColor(r, g, b)
	pdf.SetXY(x, y)
	return pdf.CellWithOption(&gopdf.Rect{W: w, H: h}, cleanText(text), gopdf.CellOption{Align: align | gopdf.Middle})
}

func drawKeyValueList(pdf *gopdf.GoPdf, x, startY, labelW, valW, rowStep float64, rows []kvRow) error {
	y := startY
	for _, row := range rows {
		if err := drawTextAt(pdf, "GoRegular", 7.8, 100, 116, 139, x, y, row.label, labelW-4); err != nil {
			return err
		}
		fontName, fontSize := "GoBold", 8.0
		if row.mono {
			fontName, fontSize = "GoMono", 7.0
		}
		if err := drawTextAt(pdf, fontName, fontSize, 15, 23, 42, x+labelW, y, row.value, valW); err != nil {
			return err
		}
		y += rowStep
	}
	return nil
}

func cleanText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
}

func truncateToFit(pdf *gopdf.GoPdf, s string, maxW float64) string {
	s = cleanText(s)
	if maxW <= 0 || s == "" {
		return s
	}
	w, err := pdf.MeasureTextWidth(s)
	if err != nil || w <= maxW {
		return s
	}
	runes := []rune(s)
	for len(runes) > 3 {
		runes = runes[:len(runes)-1]
		cand := string(runes) + "..."
		w, err := pdf.MeasureTextWidth(cand)
		if err == nil && w <= maxW {
			return cand
		}
	}
	return s
}

func fallbackDash(s string) string {
	s = cleanText(s)
	if s == "" {
		return "-"
	}
	return s
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if c := cleanText(p); c != "" {
			out = append(out, c)
		}
	}
	return strings.Join(out, sep)
}

func formatDateIST(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.In(istZone).Format("02 Jan 2006")
}

func formatTimeIST(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.In(istZone).Format("03:04 PM IST")
}

func formatFullIST(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.In(istZone).Format("02 Jan 2006, 03:04 PM IST")
}

func formatProvider(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "cashfree_production":
		return "Cashfree Payments (Live)"
	case "cashfree_sandbox":
		return "Cashfree Payments (Sandbox)"
	case "local_mock":
		return "Local Mock Gateway"
	default:
		if provider == "" {
			return "Verified Payment Gateway"
		}
		return provider
	}
}

func formatCurrency(currency string, paise int64) string {
	if paise < 0 {
		paise = -paise
	}
	rupees := paise / 100
	rem := paise % 100
	return fmt.Sprintf("%s %s.%02d", currency, formatIndianInt(rupees), rem)
}

func formatIndianInt(n int64) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	lastThree := s[len(s)-3:]
	rest := s[:len(s)-3]
	var groups []string
	for len(rest) > 2 {
		groups = append([]string{rest[len(rest)-2:]}, groups...)
		rest = rest[:len(rest)-2]
	}
	if rest != "" {
		groups = append([]string{rest}, groups...)
	}
	return strings.Join(groups, ",") + "," + lastThree
}

func amountInWords(currency string, paise int64) string {
	if paise < 0 {
		paise = -paise
	}
	whole := paise / 100
	sub := paise % 100
	prefix := currency + " "
	subUnit := "Units"
	if strings.EqualFold(strings.TrimSpace(currency), "INR") {
		prefix = "Rupees "
		subUnit = "Paise"
	}
	res := prefix + numberToWordsIndian(whole)
	if sub > 0 {
		res += " and " + numberToWordsIndian(sub) + " " + subUnit
	}
	return res + " Only"
}

func numberToWordsIndian(n int64) string {
	if n == 0 {
		return "Zero"
	}
	ones := []string{"", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten",
		"Eleven", "Twelve", "Thirteen", "Fourteen", "Fifteen", "Sixteen", "Seventeen", "Eighteen", "Nineteen"}
	ones[17] = "Seventeen"
	tens := []string{"", "", "Twenty", "Thirty", "Forty", "Fifty", "Sixty", "Seventy", "Eighty", "Ninety"}
	twoDigits := func(v int64) string {
		if v < 20 {
			return ones[v]
		}
		if v%10 == 0 {
			return tens[v/10]
		}
		return tens[v/10] + " " + ones[v%10]
	}
	var parts []string
	if crore := n / 10000000; crore > 0 {
		parts = append(parts, numberToWordsIndian(crore)+" Crore")
		n %= 10000000
	}
	if lakh := n / 100000; lakh > 0 {
		parts = append(parts, twoDigits(lakh)+" Lakh")
		n %= 100000
	}
	if thousand := n / 1000; thousand > 0 {
		parts = append(parts, twoDigits(thousand)+" Thousand")
		n %= 1000
	}
	if hundred := n / 100; hundred > 0 {
		parts = append(parts, ones[hundred]+" Hundred")
		n %= 100
	}
	if n > 0 {
		parts = append(parts, twoDigits(n))
	}
	return strings.Join(parts, " ")
}

func (s *Service) receipt(role string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id, err := pathID(r, "receipt")
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		a := requestActor(r, role)
		item, err := s.q.PaymentReceipt(r.Context(), db.PaymentReceiptParams{ID: id, Owner: a.owner()})
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		details := loadReceiptDetails(r.Context(), s.pool, item)
		data, err := buildReceiptPDF(details)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=payment-receipt-%s.pdf", uid(id)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	}
}
