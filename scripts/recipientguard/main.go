// scripts/recipientguard lists what sits at 20-byte addresses on a chain,
// before the recipient guard's height is chosen
// (docs/UPGRADE-RECIPIENT-GUARD.md): every 20-byte account, its type, its
// balances, and whether the guard would still let it be credited. It only
// reads, over gRPC. Build it on a workstation, never on a node:
//
//	go build -o recipientguard ./scripts/recipientguard
//	./recipientguard --grpc localhost:9090        # or grpc.aethchain.org:443
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/cosmos/cosmos-sdk/types/query"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"
	banktypes "github.com/cosmos/cosmos-sdk/x/bank/types"
	transfertypes "github.com/cosmos/ibc-go/v8/modules/apps/transfer/types"
	channeltypes "github.com/cosmos/ibc-go/v8/modules/core/04-channel/types"
	"google.golang.org/grpc"

	"github.com/whoyoujoshin/aether/app"
	"github.com/whoyoujoshin/aether/wallet"
	"github.com/whoyoujoshin/aether/x/escrow"
)

func main() {
	endpoint := flag.String("grpc", "localhost:9090", "a node's gRPC (TLS on port 443)")
	flag.Parse()
	app.SetAddressPrefixes()
	conn, err := grpc.NewClient(*endpoint, grpc.WithTransportCredentials(wallet.GRPCCredentials(*endpoint)))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	reg := app.MakeEncodingConfig().InterfaceRegistry
	auth, bank := authtypes.NewQueryClient(conn), banktypes.NewQueryClient(conn)

	// What the guard allows besides module accounts: the transfer
	// channels' escrows and the keyless service addresses.
	allowed := map[string]string{}
	chans, err := channeltypes.NewQueryClient(conn).Channels(ctx, &channeltypes.QueryChannelsRequest{Pagination: &query.PageRequest{Limit: 1000}})
	if err != nil {
		log.Fatalf("channels: %v", err)
	}
	for _, ch := range chans.Channels {
		if ch.PortId == transfertypes.PortID {
			allowed[transfertypes.GetEscrowAddress(ch.PortId, ch.ChannelId).String()] = "escrow of transfer/" + ch.ChannelId
		}
	}
	for _, a := range app.KeylessServiceAddresses() {
		allowed[a.String()] = "keyless service address"
	}

	var next []byte
	total, short, refused := 0, 0, 0
	for {
		res, err := auth.Accounts(ctx, &authtypes.QueryAccountsRequest{Pagination: &query.PageRequest{Key: next, Limit: 500}})
		if err != nil {
			log.Fatalf("accounts: %v", err)
		}
		for _, any := range res.Accounts {
			total++
			var acc sdk.AccountI
			if err := reg.UnpackAny(any, &acc); err != nil {
				log.Fatalf("account %s: %v", any.TypeUrl, err)
			}
			addr := acc.GetAddress()
			if len(addr) != 20 {
				continue
			}
			short++
			why, ok := allowed[addr.String()]
			if m, isModule := acc.(sdk.ModuleAccountI); isModule {
				why, ok = "module account "+m.GetName(), true
			}
			if !ok {
				why = "REFUSED by the guard: no key can sign for it"
				refused++
			}
			bal, err := bank.AllBalances(ctx, &banktypes.QueryAllBalancesRequest{Address: addr.String()})
			if err != nil {
				log.Fatalf("balances of %s: %v", addr, err)
			}
			fmt.Printf("%s\t%s\t%s\t%s\n", addr, any.TypeUrl, bal.Balances, why)
		}
		if next = res.Pagination.GetNextKey(); len(next) == 0 {
			break
		}
	}
	held, err := bank.AllBalances(ctx, &banktypes.QueryAllBalancesRequest{Address: authtypes.NewModuleAddress(escrow.ModuleName).String()})
	if err != nil {
		log.Fatalf("escrow balance: %v", err)
	}
	fmt.Printf("\n%d accounts, %d with 20-byte addresses, %d of them refused by the guard; x/escrow holds %s\n", total, short, refused, held.Balances)
	if refused > 0 {
		os.Exit(1)
	}
}
