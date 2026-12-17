package mail

import (
	"gosync/internal/config"
)

// defaultDirFrom signs emails written to MAIL_DIR when SMTP_FROM isn't set.
const defaultDirFrom = "gosync <noreply@localhost>"

// FromConfig makes the sender the settings ask for: SMTP (SMTP_HOST), a
// directory (MAIL_DIR), or nil when the server has no email.
func FromConfig(cfg config.Config) (Sender, error) {
	switch {
	case cfg.SMTPHost() != "":
		return NewSMTP(SMTPConfig{
			Host: cfg.SMTPHost(), Port: cfg.SMTPPort(),
			Username: cfg.SMTPUsername(), Password: cfg.SMTPPassword(),
			From: cfg.SMTPFrom(), TLS: cfg.SMTPTLS(),
		})
	case cfg.MailDir() != "":
		from := cfg.SMTPFrom()
		if from == "" {
			from = defaultDirFrom
		}
		return NewDir(cfg.MailDir(), from)
	default:
		return nil, nil
	}
}
