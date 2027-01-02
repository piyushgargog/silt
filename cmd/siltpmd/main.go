// siltpmd is an optional single-issuer HTTPS collaboration server.
package main

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/piyushgargog/silt/internal/team"
)

func required(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatal("missing ", key)
	}
	return v
}
func main() {
	issuer := required("SILTPM_ISSUER")
	if !strings.HasPrefix(issuer, "https://") {
		log.Fatal("HTTPS issuer required")
	}
	roles := team.Roles{}
	data, e := os.ReadFile(required("SILTPM_ROLES"))
	if e != nil || json.Unmarshal(data, &roles) != nil || len(roles) == 0 {
		log.Fatal("invalid role file")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	provider, e := oidc.NewProvider(ctx, issuer)
	if e != nil {
		log.Fatal("OIDC discovery failed")
	}
	verifier := provider.Verifier(&oidc.Config{ClientID: required("SILTPM_AUDIENCE")})
	db, e := sql.Open("pgx", required("SILTPM_DATABASE_URL"))
	if e != nil {
		log.Fatal("database configuration failed")
	}
	defer db.Close()
	if e = db.PingContext(ctx); e != nil {
		log.Fatal("cannot reach PostgreSQL")
	}
	server := team.Server{DB: db, AssetDir: os.Getenv("SILTPM_LFS_DIR"), Roles: roles, Identity: func(ctx context.Context, raw string) (string, error) {
		token, e := verifier.Verify(ctx, raw)
		if e != nil {
			return "", e
		}
		return token.Subject, nil
	}}
	if e = server.Init(); e != nil {
		log.Fatal("server initialization failed")
	}
	address := os.Getenv("SILTPM_LISTEN")
	if address == "" {
		address = "127.0.0.1:8443"
	}
	httpServer := http.Server{Addr: address, Handler: server.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	log.Fatal(httpServer.ListenAndServeTLS(required("SILTPM_CERT"), required("SILTPM_KEY")))
}
