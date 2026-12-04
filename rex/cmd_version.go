package main

import (
	"context"
	"fmt"
	"time"
)

const versionBudget = 4 * time.Second

func runVersion(ctx context.Context, io streams) error {
	ctx, cancel := context.WithTimeout(ctx, versionBudget)
	defer cancel()
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	var v struct {
		RexVersion  string `json:"rex_version"`
		APIRevision int    `json:"api_revision"`
	}
	if err := c.Call(ctx, "server.version", nil, &v); err != nil {
		return err
	}
	_, err = fmt.Fprintf(io.stdout, "%s %s (rex %s, api %d)\n", clientName, version, cleanText(v.RexVersion), v.APIRevision)
	return err
}
