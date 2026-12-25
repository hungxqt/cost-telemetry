package db

import (
	"context"
	"fmt"
	"net"
	"strconv"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/rds/auth"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// useIAMAuth sets a fresh RDS IAM authentication token as the password of
// every new connection. Tokens are valid for 15 minutes, which only matters
// when connecting; established connections stay open. IAM authentication
// requires TLS, so the URL must not use sslmode=disable.
func useIAMAuth(ctx context.Context, pcfg *pgxpool.Config, region string) error {
	if pcfg.ConnConfig.TLSConfig == nil {
		return fmt.Errorf("IAM database authentication requires TLS (sslmode=require or verify-full)")
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return fmt.Errorf("load AWS configuration for database authentication: %w", err)
	}
	pcfg.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
		endpoint := net.JoinHostPort(cc.Host, strconv.Itoa(int(cc.Port)))
		token, err := auth.BuildAuthToken(ctx, endpoint, region, cc.User, awsCfg.Credentials)
		if err != nil {
			return fmt.Errorf("build database authentication token: %w", err)
		}
		cc.Password = token
		return nil
	}
	return nil
}
