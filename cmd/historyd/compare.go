package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	txtypes "github.com/cosmos/cosmos-sdk/types/tx"
	"github.com/cosmos/gogoproto/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/whoyoujoshin/aether/history"
	"github.com/whoyoujoshin/aether/wallet"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, "; ") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// compare runs each query against historyd and a kv-indexed node, oldest first
// and newest first, page by page, and checks every TxResponse is the same,
// byte for byte. The node runs CometBFT's kv search, which loads every match:
// so each query must carry a tx.height range (lower and upper bound) unless
// --allow-unbounded, and is meant for a devnet or a narrow range on a live node.
func compare(args []string) error {
	fs := flag.NewFlagSet("compare", flag.ExitOnError)
	hist := fs.String("history", "127.0.0.1:9095", "historyd's gRPC")
	node := fs.String("node", "localhost:9090", "a kv-indexed node's gRPC")
	var queries multi
	fs.Var(&queries, "query", "a query to compare (repeat)")
	pageSize := fs.Uint64("page-size", 50, "results a page")
	allowUnbounded := fs.Bool("allow-unbounded", false, "allow queries without a tx.height range (devnets only)")
	_ = fs.Parse(args)
	if len(queries) == 0 {
		return errors.New("give at least one --query")
	}
	for _, q := range queries {
		p, err := history.Parse(q, map[string]bool{"escrow_created.terms": true, "escrow_bond_taken.seller": true})
		if err != nil {
			return err
		}
		if !*allowUnbounded && (p.MinHeight == 0 || p.MaxHeight == 0) && p.Hash == "" {
			return fmt.Errorf("%q has no tx.height range: the node would load every match (--allow-unbounded on a devnet)", q)
		}
	}
	hc, err := grpc.NewClient(*hist, grpc.WithTransportCredentials(wallet.GRPCCredentials(*hist)))
	if err != nil {
		return err
	}
	defer hc.Close()
	nc, err := grpc.NewClient(*node, grpc.WithTransportCredentials(wallet.GRPCCredentials(*node)))
	if err != nil {
		return err
	}
	defer nc.Close()
	hs, ns := txtypes.NewServiceClient(hc), txtypes.NewServiceClient(nc)

	bad := 0
	for _, q := range queries {
		for _, order := range []txtypes.OrderBy{txtypes.OrderBy_ORDER_BY_ASC, txtypes.OrderBy_ORDER_BY_DESC} {
			h, err := all(hs, q, order, *pageSize)
			if err != nil {
				return fmt.Errorf("history %q: %w", q, err)
			}
			n, err := all(ns, q, order, *pageSize)
			if err != nil {
				return fmt.Errorf("node %q: %w", q, err)
			}
			if diff := sameResponses(h, n); diff != "" {
				bad++
				fmt.Printf("DIFFER %s %q: %s\n", order, q, diff)
			} else {
				fmt.Printf("same   %s %q: %d transactions\n", order, q, len(n))
			}
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d comparison(s) differ", bad)
	}
	return nil
}

// all pages through a search with the stop rule our callers use.
func all(s txtypes.ServiceClient, q string, order txtypes.OrderBy, size uint64) ([][]byte, error) {
	var out [][]byte
	for page := uint64(1); page <= 10000; page++ {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		resp, err := s.GetTxsEvent(ctx, &txtypes.GetTxsEventRequest{Query: q, OrderBy: order, Page: page, Limit: size})
		cancel()
		if err != nil {
			// CometBFT refuses a page past the end ("page should be within").
			if status.Code(err) != codes.OK && strings.Contains(err.Error(), "page should be within") {
				return out, nil
			}
			return nil, err
		}
		if len(resp.Txs) != len(resp.TxResponses) {
			return nil, fmt.Errorf("%d txs for %d responses", len(resp.Txs), len(resp.TxResponses))
		}
		for i, r := range resp.TxResponses {
			rb, err := proto.Marshal(r)
			if err != nil {
				return nil, err
			}
			tb, err := proto.Marshal(resp.Txs[i])
			if err != nil {
				return nil, err
			}
			out = append(out, append(rb, tb...))
		}
		if uint64(len(resp.TxResponses)) < size || page*size >= resp.Total {
			return out, nil
		}
	}
	return out, nil
}

func sameResponses(h, n [][]byte) string {
	if len(h) != len(n) {
		return fmt.Sprintf("history %d transactions, node %d", len(h), len(n))
	}
	for i := range h {
		if !bytes.Equal(h[i], n[i]) {
			return fmt.Sprintf("transaction %d differs", i)
		}
	}
	return ""
}
