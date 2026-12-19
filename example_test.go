package dopbase_test

import (
	"context"
	"errors"
	"log"
	"strconv"

	dopbase "github.com/dophq/go-sdk"
)

func Example() {
	ctx := context.Background()
	client, err := dopbase.New(dopbase.Options{}) // DOPBASE_SERVER and DOPBASE_TOKEN
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()
	if err := client.Load(ctx); err != nil {
		log.Fatal(err)
	}
	log.Println(client.Get("DATABASE_URL"))
}

func ExampleLoadEnv() {
	if err := dopbase.LoadEnv(context.Background()); err != nil {
		log.Fatal(err)
	}
	// Code that reads os.Getenv now sees the secrets.
}

func ExampleOptions_validate() {
	client, err := dopbase.New(dopbase.Options{
		Validate: func(values map[string]string) error {
			var issues dopbase.Issues
			if _, err := strconv.Atoi(values["PORT"]); err != nil {
				issues = append(issues, dopbase.Issue{Key: "PORT", Message: "must be a number"})
			}
			if values["DATABASE_URL"] == "" {
				issues = append(issues, dopbase.Issue{Key: "DATABASE_URL", Message: "is required"})
			}
			if len(issues) > 0 {
				return issues
			}
			return nil
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	if err := client.Load(context.Background()); errors.Is(err, dopbase.ErrValidation) {
		log.Fatal(err) // lists each failing key on its own line
	}
}

func ExampleClient_OnChange() {
	client, _ := dopbase.New(dopbase.Options{})
	client.OnChange(func(values map[string]string, changes dopbase.ChangeSet) {
		log.Printf("reconnecting: %v changed", changes.Changed)
	}, "DATABASE_URL")
	client.OnError(func(err error) {
		var e *dopbase.Error
		if errors.As(err, &e) {
			log.Println(e.Code, e.RequestID, e)
		}
	})
}
