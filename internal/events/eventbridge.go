package events

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
)

// EventBridgeAPI is the subset of the EventBridge client that is used.
type EventBridgeAPI interface {
	PutEvents(ctx context.Context, in *eventbridge.PutEventsInput, opts ...func(*eventbridge.Options)) (*eventbridge.PutEventsOutput, error)
}

// Source is the EventBridge source of every event of the product.
const Source = "cost-telemetry"

// EventBridge publishes events to a custom bus of the cell. Rules on the bus
// (for example to a customer's ITSM through an API destination or another
// account's bus) are the integration point outside the notification channels.
type EventBridge struct {
	Client EventBridgeAPI
	BusARN string
}

// Publish implements Publisher. PutEvents accepts at most 10 entries.
func (p EventBridge) Publish(ctx context.Context, batch []Envelope) error {
	for start := 0; start < len(batch); start += 10 {
		end := min(start+10, len(batch))
		entries := make([]ebtypes.PutEventsRequestEntry, 0, end-start)
		for _, e := range batch[start:end] {
			detail, err := json.Marshal(e)
			if err != nil {
				return err
			}
			entries = append(entries, ebtypes.PutEventsRequestEntry{
				EventBusName: aws.String(p.BusARN), Source: aws.String(Source), DetailType: aws.String(e.Type),
				Detail: aws.String(string(detail)), Time: aws.Time(e.OccurredAt), Resources: []string{},
			})
		}
		out, err := p.Client.PutEvents(ctx, &eventbridge.PutEventsInput{Entries: entries})
		if err != nil {
			return fmt.Errorf("%w: %w", ErrPublish, err)
		}
		if out.FailedEntryCount > 0 {
			var codes []string
			for _, r := range out.Entries {
				if r.ErrorCode != nil {
					codes = append(codes, aws.ToString(r.ErrorCode))
				}
			}
			return fmt.Errorf("%w: %d of %d entries failed (%s)", ErrPublish, out.FailedEntryCount, len(entries), strings.Join(codes, ", "))
		}
	}
	return nil
}
