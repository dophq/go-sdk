// Package dopbase is the Go SDK for [Dopbase], the open-source, self-hosted
// secrets manager. It loads the secrets and environment variables of a Dopbase
// [environment] into a Go program at runtime, with a [runner token], so no
// .env file travels with the code.
//
// Set DOPBASE_SERVER and DOPBASE_TOKEN, then:
//
//	client, err := dopbase.New(dopbase.Options{})
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer client.Close()
//	if err := client.Load(ctx); err != nil {
//		log.Fatal(err)
//	}
//	dsn := client.Get("DATABASE_URL")
//
// The client keeps the values in memory and checks for changes with a
// conditional request: polling on servers, a TTL on serverless platforms. It
// keeps an encrypted copy of the last good values, so a cold start or a
// Dopbase outage doesn't take the program down.
//
// For code that reads os.Getenv, LoadEnv fills the environment the way a .env
// loader does.
//
// To set up a server and create a token, follow the [quick start]. The
// [runtime API] describes the endpoint the client calls.
//
// [Dopbase]: https://dopbase.com
// [environment]: https://docs.dopbase.com/guide/projects-environments-secrets
// [runner token]: https://docs.dopbase.com/reference/glossary#runner-token
// [quick start]: https://docs.dopbase.com/guide/quick-start
// [runtime API]: https://docs.dopbase.com/reference/api#runtime-secrets-for-runner-tokens
package dopbase
