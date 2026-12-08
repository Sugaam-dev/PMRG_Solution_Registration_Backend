package notifications

import (
	"fmt"
	"html"
	"strings"

	"github.com/pmrg-solution/pmrg-backend/internal/platform/database/db"
)

type emailTheme struct {
	Badge       string
	BadgeBg     string
	BadgeColor  string
	Heading     string
	FooterNote  string
}

func themeForEvent(eventType, title string) emailTheme {
	switch {
	case eventType == "registration_verification":
		return emailTheme{
			Badge:      "Account Verification",
			BadgeBg:    "#0ea5e9",
			BadgeColor: "#ffffff",
			Heading:    "Verify Your PMRG Solution Account",
			FooterNote: "This verification code expires in 10 minutes. If you did not register on PMRG Solution, you can safely ignore this email.",
		}
	case eventType == "password_reset_otp":
		return emailTheme{
			Badge:      "Password Recovery",
			BadgeBg:    "#0ea5e9",
			BadgeColor: "#ffffff",
			Heading:    "Reset Your PMRG Solution Password",
			FooterNote: "This verification code expires in 10 minutes. If you did not request a password reset, you can safely ignore this email.",
		}
	case eventType == "admin_mfa_otp":
		return emailTheme{
			Badge:      "Admin Security",
			BadgeBg:    "#6366f1",
			BadgeColor: "#ffffff",
			Heading:    "Admin Sign-In Verification Code",
			FooterNote: "This one-time code expires in 10 minutes. If you did not attempt to sign in, please review your account security immediately.",
		}
	case eventType == "interview_booked_admin":
		return emailTheme{
			Badge:      "Admin Slot Alert",
			BadgeBg:    "#0284c7",
			BadgeColor: "#ffffff",
			Heading:    title,
			FooterNote: "Sign in to the PMRG Admin Panel to inspect the candidate, set or update the meeting link, or manage interview schedules.",
		}
	case strings.HasPrefix(eventType, "interview_"):
		return emailTheme{
			Badge:      "Interaction & Interview",
			BadgeBg:    "#0284c7",
			BadgeColor: "#ffffff",
			Heading:    title,
			FooterNote: "Check your PMRG Candidate Portal dashboard anytime for your latest schedule and meeting link.",
		}
	case strings.HasPrefix(eventType, "selection_"):
		isSelected := eventType == "selection_selected" || strings.Contains(strings.ToLower(title), "selected") && !strings.Contains(strings.ToLower(title), "not")
		bg := "#059669"
		if !isSelected {
			bg = "#475569"
		}
		return emailTheme{
			Badge:      "Admissions Decision",
			BadgeBg:    bg,
			BadgeColor: "#ffffff",
			Heading:    title,
			FooterNote: "Sign in to your PMRG Candidate Portal to view your full admissions status and next steps.",
		}
	case eventType == "payment_available":
		heading := title
		if strings.TrimSpace(heading) == "" {
			heading = "Payment Activated - Complete Your Admission Payment"
		}
		return emailTheme{
			Badge:      "Payment Activated",
			BadgeBg:    "#059669",
			BadgeColor: "#ffffff",
			Heading:    heading,
			FooterNote: "Please check your PMRG Solution dashboard and complete your payment before the deadline to confirm your reserved internship seat.",
		}
	case strings.HasPrefix(eventType, "payment_"):
		return emailTheme{
			Badge:      "Admission Payments",
			BadgeBg:    "#0d9488",
			BadgeColor: "#ffffff",
			Heading:    title,
			FooterNote: "You can download receipts and track payment status anytime from the Admission Payments page in your portal.",
		}
	default:
		heading := title
		if strings.TrimSpace(heading) == "" {
			heading = "PMRG Solution Notification"
		}
		return emailTheme{
			Badge:      "PMRG Notification",
			BadgeBg:    "#2563eb",
			BadgeColor: "#ffffff",
			Heading:    heading,
			FooterNote: "This is an automated message from the PMRG Solution Internship & Admissions Platform.",
		}
	}
}

func extractOTPCode(body string) string {
	for _, field := range strings.Fields(body) {
		clean := strings.Trim(field, ".,:;!?")
		if len(clean) == 6 {
			allDigits := true
			for i := 0; i < 6; i++ {
				if clean[i] < '0' || clean[i] > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				return clean
			}
		}
	}
	return ""
}

func sanitizeHeaderText(s string) string {
	return strings.Join(strings.Fields(strings.NewReplacer("\r", " ", "\n", " ").Replace(s)), " ")
}

var simpleDetailKeys = map[string]bool{
	"Candidate":        true,
	"Email":            true,
	"Programme":        true,
	"Batch":            true,
	"Date":             true,
	"Time":             true,
	"Duration":         true,
	"Meeting Link":     true,
	"Reason":           true,
	"Track":            true,
	"Cohort":           true,
	"Amount":           true,
	"Base Fee":         true,
	"GST":              true,
	"GST (18%)":        true,
	"Total Payable":    true,
	"Payment Deadline": true,
	"Payment Window":   true,
	"Dashboard Link":   true,
	"Payments Link":    true,
	"Status":           true,
}

// renderEmailHTML wraps any notification into a branded PMRG Solution responsive HTML email.
func renderEmailHTML(message db.ClaimEmailNotificationRow) string {
	message.Title = sanitizeHeaderText(message.Title)
	theme := themeForEvent(message.EventType, message.Title)
	otpCode := ""
	if message.EventType == "registration_verification" || message.EventType == "admin_mfa_otp" || message.EventType == "password_reset_otp" {
		otpCode = extractOTPCode(message.Body)
	}

	paragraphs := strings.Split(strings.TrimSpace(message.Body), "\n")
	var introHTML strings.Builder
	var detailRows strings.Builder
	var dashboardURL, paymentsURL string
	for _, p := range paragraphs {
		line := strings.TrimSpace(p)
		if line == "" {
			continue
		}
		if colonIdx := strings.Index(line, ":"); colonIdx > 0 && colonIdx <= 24 {
			key := strings.TrimSpace(line[:colonIdx])
			val := strings.TrimSpace(line[colonIdx+1:])
			isSimpleKey := key != "" && !strings.ContainsAny(key, ".,!?") && (simpleDetailKeys[key] || strings.HasPrefix(key, "GST ("))
			if isSimpleKey && val != "" {
				lowerVal := strings.ToLower(val)
				isHTTP := strings.HasPrefix(lowerVal, "https://") || strings.HasPrefix(lowerVal, "http://")
				if key == "Dashboard Link" && isHTTP {
					dashboardURL = val
					continue
				}
				if key == "Payments Link" && isHTTP {
					paymentsURL = val
					continue
				}
				valHTML := html.EscapeString(val)
				if key == "Meeting Link" && isHTTP {
					safeURL := html.EscapeString(val)
					valHTML = fmt.Sprintf(
						`<a href="%s" style="color:#0284c7;font-weight:600;text-decoration:underline;">Join Interview Meeting</a><div style="margin-top:4px;font-size:12px;font-weight:400;color:#475569;word-break:break-all;">%s</div>`,
						safeURL, safeURL,
					)
				}
				valStyle := "padding:8px 12px;border-bottom:1px solid #e2e8f0;font-size:14px;font-weight:600;color:#0f172a;vertical-align:top;"
				if key == "Total Payable" {
					valStyle = "padding:8px 12px;border-bottom:1px solid #e2e8f0;font-size:15px;font-weight:700;color:#0369a1;vertical-align:top;"
				}
				detailRows.WriteString(fmt.Sprintf(`
                  <tr>
                    <td width="140" style="padding:8px 12px;border-bottom:1px solid #e2e8f0;font-size:13px;font-weight:700;color:#475569;vertical-align:top;">%s</td>
                    <td style="%s">%s</td>
                  </tr>`, html.EscapeString(key), valStyle, valHTML))
				continue
			}
		}
		introHTML.WriteString(fmt.Sprintf(
			`<p style="margin:0 0 12px 0;font-size:15px;line-height:1.6;color:#334155;">%s</p>`,
			html.EscapeString(line),
		))
	}

	detailsCard := ""
	if detailRows.Len() > 0 {
		detailsCard = fmt.Sprintf(`
              <table role="presentation" width="100%%" cellspacing="0" cellpadding="0" bgcolor="#f8fafc" style="margin:16px 0 18px 0;background-color:#f8fafc;border:1px solid #cbd5e1;border-radius:12px;border-collapse:separate;">
                %s
              </table>`, detailRows.String())
	}

	ctaBlock := ""
	if paymentsURL != "" || dashboardURL != "" {
		primaryURL := paymentsURL
		primaryLabel := "Complete Payment Now"
		if primaryURL == "" {
			primaryURL = dashboardURL
			primaryLabel = "Check Dashboard"
		}
		secondaryHTML := ""
		if dashboardURL != "" && dashboardURL != primaryURL {
			secondaryHTML = fmt.Sprintf(
				`<div style="margin-top:10px;font-size:13px;color:#475569;">Or review your application in your <a href="%s" style="color:#0284c7;font-weight:600;text-decoration:underline;">Candidate Dashboard</a></div>`,
				html.EscapeString(dashboardURL),
			)
		}
		ctaBlock = fmt.Sprintf(`
              <table role="presentation" width="100%%" cellspacing="0" cellpadding="0" style="margin:20px 0 8px 0;">
                <tr>
                  <td align="center">
                    <a href="%s" style="display:inline-block;padding:13px 28px;border-radius:10px;background-color:#059669;color:#ffffff;font-size:15px;font-weight:700;text-decoration:none;">%s</a>
                    %s
                  </td>
                </tr>
              </table>`, html.EscapeString(primaryURL), primaryLabel, secondaryHTML)
	}

	otpBlock := ""
	if otpCode != "" {
		otpBlock = fmt.Sprintf(`
			<table role="presentation" width="100%%" cellspacing="0" cellpadding="0" bgcolor="#0a132a" style="margin:20px 0;border-radius:14px;background-color:#0a132a;border:1px solid #1e3a8a;">
				<tr>
					<td align="center" bgcolor="#0a132a" style="padding:20px;background-color:#0a132a;text-align:center;">
						<div style="font-size:11px;letter-spacing:2px;text-transform:uppercase;color:#38bdf8;font-weight:700;margin-bottom:8px;">
							One-Time Verification Code
						</div>
						<div style="font-family:'Courier New',Courier,monospace;font-size:34px;font-weight:800;letter-spacing:8px;color:#ffffff;">
							%s
						</div>
						<div style="margin-top:8px;font-size:12px;color:#94a3b8;">
							Valid for 10 minutes
						</div>
					</td>
				</tr>
			</table>`, html.EscapeString(otpCode))
	}

	return fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>%s</title>
</head>
<body bgcolor="#f1f5f9" style="margin:0;padding:0;background-color:#f1f5f9;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,Helvetica,Arial,sans-serif;">
  <table role="presentation" width="100%%" cellspacing="0" cellpadding="0" bgcolor="#f1f5f9" style="background-color:#f1f5f9;padding:32px 16px;">
    <tr>
      <td align="center">
        <table role="presentation" width="600" cellspacing="0" cellpadding="0" bgcolor="#ffffff" style="width:100%%;max-width:600px;background-color:#ffffff;border-radius:20px;overflow:hidden;border:1px solid #cbd5e1;">
          <!-- Header -->
          <tr>
            <td bgcolor="#0a132a" style="background-color:#0a132a;background:linear-gradient(135deg,#020617 0%%,#0a132a 55%%,#172554 100%%);padding:28px 32px;">
              <div style="font-size:12px;font-weight:700;letter-spacing:2px;text-transform:uppercase;color:#38bdf8;">
                PMRG Solution
              </div>
              <table role="presentation" cellspacing="0" cellpadding="0" style="margin-top:10px;">
                <tr>
                  <td bgcolor="%s" style="padding:5px 14px;border-radius:999px;background-color:%s;color:%s;font-size:11px;font-weight:700;letter-spacing:0.5px;">
                    %s
                  </td>
                </tr>
              </table>
              <h1 style="margin:14px 0 0 0;font-size:22px;line-height:1.3;font-weight:700;color:#ffffff;">
                %s
              </h1>
            </td>
          </tr>
          <!-- Body -->
          <tr>
            <td bgcolor="#ffffff" style="background-color:#ffffff;padding:28px 32px 24px 32px;">
              %s
              %s
              %s
              %s
              <div style="margin-top:20px;padding-top:16px;border-top:1px solid #e2e8f0;font-size:12px;line-height:1.5;color:#64748b;">
                %s
              </div>
            </td>
          </tr>
          <!-- Footer -->
          <tr>
            <td bgcolor="#f8fafc" style="background-color:#f8fafc;padding:18px 32px;border-top:1px solid #e2e8f0;text-align:center;">
              <p style="margin:0;font-size:12px;color:#64748b;">
                PMRG Solution &middot; Industry Internship &amp; Admissions Platform
              </p>
            </td>
          </tr>
        </table>
      </td>
    </tr>
  </table>
</body>
</html>`,
		html.EscapeString(theme.Heading),
		theme.BadgeBg,
		theme.BadgeBg,
		theme.BadgeColor,
		html.EscapeString(theme.Badge),
		html.EscapeString(theme.Heading),
		otpBlock,
		introHTML.String(),
		detailsCard,
		ctaBlock,
		html.EscapeString(theme.FooterNote),
	)
}
