package dopbasetest_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	dopbase "github.com/dophq/go-sdk"
	"github.com/dophq/go-sdk/dopbasetest"
)

func TestServesTheValuesAndFiresChangeEventsOnSet(t *testing.T) {
	ctx := context.Background()
	client := dopbasetest.New(map[string]string{"FLAG": "off"}, dopbasetest.Options{Environment: "ci"})
	defer client.Close()
	if err := client.Load(ctx); err != nil {
		t.Fatal(err)
	}
	var changes []dopbase.ChangeSet
	client.OnChange(func(_ map[string]string, ch dopbase.ChangeSet) { changes = append(changes, ch) })

	if err := client.Set(ctx, map[string]string{"FLAG": "on"}); err != nil {
		t.Fatal(err)
	}
	snapshot, _ := client.Snapshot()
	if client.Get("FLAG") != "on" || snapshot.Environment != "ci" {
		t.Errorf("FLAG = %q, environment = %q", client.Get("FLAG"), snapshot.Environment)
	}
	if !reflect.DeepEqual(changes, []dopbase.ChangeSet{{Changed: []string{"FLAG"}}}) {
		t.Errorf("changes = %+v", changes)
	}
}

func TestRunsValidateLikeTheRealClient(t *testing.T) {
	client := dopbasetest.New(map[string]string{}, dopbasetest.Options{
		Validate: func(v map[string]string) error {
			if v["PORT"] == "" {
				return dopbase.Issues{{Key: "PORT", Message: "is required"}}
			}
			return nil
		},
	})
	defer client.Close()
	err := client.Load(context.Background())
	var e *dopbase.Error
	if !errors.As(err, &e) || e.Code != "SCHEMA_INVALID" || e.Issues[0].Key != "PORT" {
		t.Errorf("err = %v", err)
	}
}

func TestNewRefusesASecondOptions(t *testing.T) {
	defer func() {
		if got := recover(); got != "dopbasetest.New takes at most one Options" {
			t.Errorf("recovered %v", got)
		}
	}()
	dopbasetest.New(nil, dopbasetest.Options{Environment: "a"}, dopbasetest.Options{Environment: "b"})
}
