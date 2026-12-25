package main

import (
	"context"
	"github.com/dagulv/kharoborathus/internal/adapter/researchhttp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"log"
	"os"
)

func main() {
	c := researchhttp.Client{Base: os.Getenv("RESEARCH_URL"), Token: os.Getenv("RESEARCH_TOKEN")}
	if e := c.MCP().Run(context.Background(), &mcp.StdioTransport{}); e != nil {
		log.Fatal(e)
	}
}
