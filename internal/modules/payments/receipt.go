package payments

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
	"github.com/signintech/gopdf"
	"golang.org/x/image/font/gofont/goregular"
)

func receiptPDF(r db.PaymentReceiptRow) ([]byte, error) {
	var pdf gopdf.GoPdf
	pdf.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4})
	pdf.AddPage()
	if err := pdf.AddTTFFontData("Go Regular", goregular.TTF); err != nil {
		return nil, err
	}
	if err := pdf.SetFont("Go Regular", "", 12); err != nil {
		return nil, err
	}
	lines := []string{
		r.Issuer, "Internship admission payment receipt", "", "Receipt: " + uid(r.ID),
		"Candidate: " + r.CandidateName, "Enrollment: " + uid(r.EnrollmentID),
		"Programme: " + r.ProgrammeName, "Order: " + uid(r.MerchantOrderID),
		"Provider payment: " + r.ProviderPaymentID, fmt.Sprintf("Verified amount: %s %d.%02d", r.Currency, r.AmountPaise/100, r.AmountPaise%100),
		"Payment completed: " + r.CompletedAt.Time.UTC().Format(time.RFC3339),
		"Payment verification: Verified",
	}
	y := 65.0
	for _, line := range lines {
		line = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, line)
		runes := []rune(line)
		for len(runes) > 75 {
			pdf.SetXY(48, y)
			if err := pdf.Text(string(runes[:75])); err != nil {
				return nil, err
			}
			runes = runes[75:]
			y += 18
		}
		pdf.SetXY(48, y)
		if err := pdf.Text(string(runes)); err != nil {
			return nil, err
		}
		y += 22
	}
	var out bytes.Buffer
	if _, err := pdf.WriteTo(&out); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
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
		data, err := receiptPDF(item)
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
