package mail

import (
	"context"
	"fmt"
	netmail "net/mail"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"

	"github.com/danotchuuy/radio/internal/config"
)

type sesSender struct {
	client *sesv2.Client
	from   string
}

func newSES(c *config.Config) (*sesSender, error) {
	from, err := fromHeader(c)
	if err != nil {
		return nil, err
	}
	client := sesv2.New(sesv2.Options{
		Region:      c.SESRegion,
		Credentials: credentials.NewStaticCredentialsProvider(c.SESAccessKeyID, c.SESSecretAccessKey, ""),
	})
	return &sesSender{client: client, from: from}, nil
}

// fromHeader shows the site's name beside the sending address, unless
// EMAIL_FROM already carries a display name.
func fromHeader(c *config.Config) (string, error) {
	a, err := netmail.ParseAddress(c.EmailFrom)
	if err != nil {
		return "", fmt.Errorf("mail: EMAIL_FROM is not a valid address: %w", err)
	}
	if a.Name == "" {
		a.Name = c.SiteName
	}
	return a.String(), nil
}

func (s *sesSender) Send(ctx context.Context, m Message) error {
	utf8 := aws.String("UTF-8")
	body := &types.Body{Text: &types.Content{Data: aws.String(m.Text), Charset: utf8}}
	if m.HTML != "" {
		body.Html = &types.Content{Data: aws.String(m.HTML), Charset: utf8}
	}
	_, err := s.client.SendEmail(ctx, &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(s.from),
		Destination:      &types.Destination{ToAddresses: []string{m.To}},
		Content: &types.EmailContent{Simple: &types.Message{
			Subject: &types.Content{Data: aws.String(m.Subject), Charset: utf8},
			Body:    body,
		}},
	})
	if err != nil {
		return fmt.Errorf("mail: SES send: %w", err)
	}
	return nil
}
