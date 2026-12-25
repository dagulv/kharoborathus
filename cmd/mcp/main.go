package main

import (
	"context"
	"log"
	"os"

	"github.com/dagulv/kharoborathus/internal/adapter/coreapi"
	adapter "github.com/dagulv/kharoborathus/internal/adapter/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	c, err := coreapi.New(os.Getenv("KHARO_API"))
	if err != nil {
		log.Fatal(err)
	}
	s, err := adapter.New(c, adapter.Options{Worker: os.Getenv("KHARO_WORKER") == "true", Reviews: os.Getenv("KHARO_REVIEWS") == "true", Verification: os.Getenv("KHARO_VERIFY") == "true", Session: os.Getenv("KHARO_ADMIN_SESSION"), DuckDB: os.Getenv("KHARO_DUCKDB"), LocalCases: os.Getenv("KHARO_LOCAL_CASES") == "true", Discovery: os.Getenv("KHARO_DISCOVERY") == "true"})
	if err != nil {
		log.Fatal(err)
	}
	if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Fatal(err)
	}
}
