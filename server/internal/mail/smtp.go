package mail

import (
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"remote-control/server/internal/settings"
)

func Send(cfg settings.Settings, to, subject, body string) error {
	if strings.TrimSpace(cfg.SMTPHost) == "" || cfg.SMTPPort == 0 || strings.TrimSpace(cfg.SMTPUsername) == "" || cfg.SMTPPassword == "" || strings.TrimSpace(cfg.SMTPFrom) == "" {
		return fmt.Errorf("SMTP 配置不完整")
	}
	from, err := mail.ParseAddress(cfg.SMTPFrom)
	if err != nil || from.Address != cfg.SMTPFrom {
		return fmt.Errorf("SMTP_FROM 不是有效邮箱地址")
	}
	recipient, err := mail.ParseAddress(to)
	if err != nil || recipient.Address != to {
		return fmt.Errorf("收件邮箱地址无效")
	}
	host := strings.TrimSpace(cfg.SMTPHost)
	serverName := strings.TrimSpace(cfg.SMTPTLSServerName)
	if serverName == "" {
		serverName = host
	}
	addr := net.JoinHostPort(host, strconv.Itoa(cfg.SMTPPort))
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).Dial("tcp", addr)
	if err != nil {
		return fmt.Errorf("连接 SMTP 服务器失败: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("SMTP 握手失败: %w", err)
	}
	defer client.Close()
	if ok, _ := client.Extension("STARTTLS"); !ok {
		return fmt.Errorf("SMTP 服务器未提供 STARTTLS")
	}
	if err := client.StartTLS(&tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}); err != nil {
		return fmt.Errorf("SMTP TLS 握手失败: %w", err)
	}
	auth := smtp.PlainAuth("", cfg.SMTPUsername, cfg.SMTPPassword, host)
	if err := client.Auth(auth); err != nil {
		return fmt.Errorf("SMTP 认证失败: %w", err)
	}
	if err := client.Mail(cfg.SMTPFrom); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	writer, err := client.Data()
	if err != nil {
		return err
	}
	message := []byte("From: " + cfg.SMTPFrom + "\r\nTo: " + to + "\r\nSubject: " + mime.QEncoding.Encode("UTF-8", subject) + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n" + body + "\r\n")
	if _, err := writer.Write(message); err != nil {
		_ = writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	return client.Quit()
}
