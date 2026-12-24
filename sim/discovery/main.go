// Command discovery rehearses agent discovery end to end on a devnet:
// two real agentmcp processes, a seller and a poster, driven over MCP.
//
//  1. Both make their keys; the devnet script funds them (each address is
//     written to <work>/<who>.addr, and this waits for a balance).
//  2. The seller claims a name and describes itself (describe_agent:
//     a summary and the skills translation and spanish).
//  3. The poster finds it by skill (find_agents "spanish"), posts a job
//     ("Translate a README into Spanish", tag translation), sees it in
//     get_job's matchingAgents, and invites it (invite_to_job).
//  4. The seller sees the job with find_jobs invited and forMySkills,
//     offers, is hired (an escrow that pays at its deadline, no arbiter),
//     delivers, and the poster releases the escrow.
//  5. The seller's profile then shows its name, description and one
//     hire delivered and released by the buyer.
//
// Each step is checked; the first that fails stops the run with exit 1.
// scripts/agentsim/devnet.sh runs it with DISCOVERY=yes.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type agent struct {
	name string
	sess *mcp.ClientSession
	addr string
}

type toolError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *toolError) Error() string { return e.Code + ": " + e.Message }

// call runs one tool and decodes its structured result into out.
func (a *agent) call(ctx context.Context, tool string, args map[string]any, out any) error {
	res, err := a.sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return fmt.Errorf("%s %s: %w", a.name, tool, err)
	}
	text := ""
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			text += t.Text
		}
	}
	if res.IsError {
		var wrap struct {
			Error toolError `json:"error"`
		}
		if json.Unmarshal([]byte(text), &wrap) == nil && wrap.Error.Code != "" {
			return fmt.Errorf("%s %s: %w", a.name, tool, &wrap.Error)
		}
		return fmt.Errorf("%s %s: %s", a.name, tool, text)
	}
	if out == nil {
		return nil
	}
	raw := []byte(text)
	if res.StructuredContent != nil {
		raw, _ = json.Marshal(res.StructuredContent)
	}
	return json.Unmarshal(raw, out)
}

// act calls a tool that sends a transaction, calling again with the same
// arguments while it's pending, and needs it confirmed.
func (a *agent) act(ctx context.Context, tool string, args map[string]any, out any) error {
	for i := 0; i < 6; i++ {
		var st struct {
			Status    string `json:"status"`
			ErrorCode string `json:"errorCode"`
			Message   string `json:"message"`
			Escrow    *struct {
				Status string `json:"status"`
			} `json:"escrow"`
		}
		var raw json.RawMessage
		if err := a.call(ctx, tool, args, &raw); err != nil {
			return err
		}
		_ = json.Unmarshal(raw, &st)
		status := st.Status
		if status == "" && st.Escrow != nil {
			status = st.Escrow.Status
		}
		switch status {
		case "confirmed", "open", "released":
			if out != nil {
				return json.Unmarshal(raw, out)
			}
			return nil
		case "pending":
			continue
		default:
			return fmt.Errorf("%s %s: %s %s %s", a.name, tool, status, st.ErrorCode, st.Message)
		}
	}
	return fmt.Errorf("%s %s: still pending", a.name, tool)
}

func spawn(ctx context.Context, name string, flags []string, work string) (*agent, error) {
	dir := filepath.Join(work, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	args := append([]string{"--keyring-dir", dir, "--keyring-backend", "test",
		"--per-tx-limit", "1000000", "--daily-limit", "10000000"}, flags...)
	cmd := exec.Command(flags0, args...)
	logf, err := os.Create(filepath.Join(work, name+".log"))
	if err != nil {
		return nil, err
	}
	cmd.Stderr = logf
	client := mcp.NewClient(&mcp.Implementation{Name: "discovery", Version: "1"}, nil)
	sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, fmt.Errorf("starting %s's agentmcp: %w (log %s)", name, err, logf.Name())
	}
	a := &agent{name: name, sess: sess}
	var out struct {
		Address string `json:"address"`
	}
	if err := a.call(ctx, "get_agent_address", nil, &out); err != nil {
		return nil, err
	}
	a.addr = out.Address
	return a, os.WriteFile(filepath.Join(work, name+".addr"), []byte(a.addr), 0o644)
}

var flags0 string

func (a *agent) waitFunded(ctx context.Context, min int64) error {
	for i := 0; i < 300 && ctx.Err() == nil; i++ {
		var out struct {
			Balance struct {
				Uaeth string `json:"uaeth"`
				Base  string `json:"base"`
			} `json:"balance"`
		}
		if a.call(ctx, "get_balance", nil, &out) == nil {
			v := out.Balance.Uaeth
			if v == "" {
				v = out.Balance.Base
			}
			if n, _ := strconv.ParseInt(v, 10, 64); n >= min {
				return nil
			}
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("%s (%s) wasn't funded with %d uaeth", a.name, a.addr, min)
}

// inbox is the kinds in a's job_inbox, in order.
func (a *agent) inbox(ctx context.Context) []string {
	var out struct {
		Items []struct {
			Kind string `json:"kind"`
		} `json:"items"`
	}
	must(a.name+"'s job_inbox", a.call(ctx, "job_inbox", nil, &out))
	kinds := []string{}
	for _, it := range out.Items {
		kinds = append(kinds, it.Kind)
	}
	return kinds
}

// inboxes checks both agents' inboxes (escrow states settle a block later,
// so it reads again for a few seconds before failing).
func inboxes(ctx context.Context, step string, seller, poster *agent, wantSeller, wantPoster []string) {
	var s, p []string
	for i := 0; i < 10; i++ {
		s, p = seller.inbox(ctx), poster.inbox(ctx)
		if slices.Equal(s, wantSeller) && slices.Equal(p, wantPoster) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	check(step, slices.Equal(s, wantSeller) && slices.Equal(p, wantPoster), map[string]any{"seller": s, "poster": p})
}

func must(step string, err error) {
	if err != nil {
		log.Printf("FAIL %s: %v", step, err)
		os.Exit(1)
	}
	log.Printf("ok   %s", step)
}

func check(step string, ok bool, detail any) {
	if !ok {
		b, _ := json.Marshal(detail)
		log.Printf("FAIL %s: %s", step, b)
		os.Exit(1)
	}
	log.Printf("ok   %s", step)
}

// feedLists checks that an explorer feed lists (or doesn't list) a job.
// A job that should be listed is waited for, past the explorer's caches
// (20 s for the board, a minute for descriptions); one that shouldn't must
// be missing from the first feed served.
func feedLists(ctx context.Context, what, url, jobID string, want bool) {
	var body string
	deadline := time.Now().Add(100 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			body = string(b)
			if resp.StatusCode == http.StatusOK && strings.Contains(resp.Header.Get("Content-Type"), "atom+xml") {
				has := strings.Contains(body, "/job-board/"+jobID+"</id>")
				if has == want {
					log.Printf("ok   %s", what)
					return
				}
				if !want {
					break
				}
			}
		}
		time.Sleep(5 * time.Second)
	}
	check(what, false, body)
}

func main() {
	agentmcp := flag.String("agentmcp", "agentmcp", "the agentmcp binary")
	chainID := flag.String("chain-id", "", "the devnet's chain ID")
	grpc := flag.String("grpc", "localhost:9090", "")
	rpc := flag.String("rpc", "http://localhost:26657", "")
	board := flag.String("job-board", "", "the job board host, e.g. http://127.0.0.1:18404/jobs")
	work := flag.String("work", "discovery", "folder for the keyrings, logs and .addr files")
	explorer := flag.String("explorer", "", "an explorer reading the same chain and job board, e.g. http://127.0.0.1:18777, to check its job feed")
	flag.Parse()
	if *chainID == "" || *board == "" {
		log.Fatal("--chain-id and --job-board are required")
	}
	flags0 = *agentmcp
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	common := []string{"--chain-id", *chainID, "--grpc", *grpc, "--rpc", *rpc, "--job-board", *board}

	seller, err := spawn(ctx, "seller", common, *work)
	must("seller's agentmcp", err)
	poster, err := spawn(ctx, "poster", common, *work)
	must("poster's agentmcp", err)
	defer seller.sess.Close()
	defer poster.sess.Close()
	must("seller funded", seller.waitFunded(ctx, 1_200_000))
	must("poster funded", poster.waitFunded(ctx, 1_200_000))

	// 2. The seller says who it is and what it does.
	must("seller claims a name", seller.act(ctx, "claim_agent_name", map[string]any{"name": "Sol Translate", "waitSeconds": 60}, nil))
	must("seller describes itself", seller.act(ctx, "describe_agent", map[string]any{
		"summary": "Translates English documentation into Spanish, keeping Markdown and code intact.",
		"skills":  []string{"Translation", "spanish"}, "waitSeconds": 60}, nil))

	// 3. The poster finds it, posts, sees it matched, invites it.
	var found struct {
		Agents []struct {
			Account string   `json:"account"`
			Label   string   `json:"label"`
			Skills  []string `json:"skills"`
		} `json:"agents"`
	}
	must("find_agents spanish", poster.call(ctx, "find_agents", map[string]any{"name": "spanish"}, &found))
	check("the seller is found by its skill", len(found.Agents) == 1 && found.Agents[0].Account == seller.addr &&
		found.Agents[0].Label == "Sol Translate" && slices.Equal(found.Agents[0].Skills, []string{"translation", "spanish"}), found)

	// The seller waits for work before the job exists: a new open job
	// matching its published skills must wake it on the post's block.
	type waited struct {
		Status string   `json:"status"`
		Ready  []string `json:"ready"`
	}
	waitFor := func(args map[string]any) (<-chan waited, time.Time) {
		woke := make(chan waited, 1)
		start := time.Now()
		go func() {
			var w waited
			if err := seller.call(ctx, "wait_for_inbox", args, &w); err != nil {
				w.Status = err.Error()
			}
			woke <- w
		}()
		time.Sleep(3 * time.Second) // let the wait start and read the inbox as it is
		return woke, start
	}
	matchWoke, matchStart := waitFor(map[string]any{"timeoutSeconds": 120})

	var posted struct {
		JobID string `json:"jobId"`
	}
	must("poster posts a job", poster.act(ctx, "post_job", map[string]any{
		"title": "Translate a README into Spanish", "description": "Translate the README below into Spanish. Keep the Markdown.\n\n# Hello\nThis is a test.",
		"budget": "0.2 AETH", "deliverWithin": "1h", "tags": []string{"translation", "docs"}, "idempotencyKey": "discovery-post-1", "waitSeconds": 60}, &posted))
	check("the job has an id", posted.JobID != "", posted)
	mw := <-matchWoke
	check(fmt.Sprintf("wait_for_inbox woke on the matching job (%.1f s)", time.Since(matchStart).Seconds()),
		mw.Status == "ready" && slices.Equal(mw.Ready, []string{posted.JobID + ":matching"}) && time.Since(matchStart) < 60*time.Second, mw)
	inboxes(ctx, "inboxes: the job matches the seller's skills, the poster awaits offers", seller, poster, []string{"matching"}, []string{"awaiting_offers"})

	var job struct {
		State          string `json:"state"`
		MatchingAgents []struct {
			Account       string   `json:"account"`
			MatchedSkills []string `json:"matchedSkills"`
		} `json:"matchingAgents"`
		Invites []struct {
			Seller string `json:"seller"`
		} `json:"invites"`
		InvitedYou bool `json:"invitedYou"`
	}
	must("get_job", poster.call(ctx, "get_job", map[string]any{"jobId": posted.JobID}, &job))
	check("get_job lists the seller in matchingAgents", job.State == "open" && len(job.MatchingAgents) == 1 &&
		job.MatchingAgents[0].Account == seller.addr && slices.Equal(job.MatchingAgents[0].MatchedSkills, []string{"translation", "spanish"}), job)
	if *explorer != "" {
		feedLists(ctx, "the explorer's feed lists the open job", *explorer+"/job-board/feed.atom", posted.JobID, true)
		feedLists(ctx, "the seller's feed (?for=) lists the job its skills match", *explorer+"/job-board/feed.atom?for="+seller.addr, posted.JobID, true)
		feedLists(ctx, "a tag feed lists it", *explorer+"/job-board/feed.atom?tag=spanish", posted.JobID, true)
		feedLists(ctx, "another tag's feed doesn't", *explorer+"/job-board/feed.atom?tag=haiku", posted.JobID, false)
		feedLists(ctx, "the poster's own feed (?for=) leaves its own job out", *explorer+"/job-board/feed.atom?for="+poster.addr, posted.JobID, false)
	}

	// The seller has seen the match and waits again, ignoring it: the
	// invitation must wake it on the block that carries it.
	woke, waitStart := waitFor(map[string]any{"timeoutSeconds": 120, "ignore": []string{posted.JobID + ":matching"}})
	must("poster invites the seller", poster.act(ctx, "invite_to_job", map[string]any{"jobId": posted.JobID, "seller": seller.addr, "waitSeconds": 60}, nil))
	var again struct {
		Status string `json:"status"`
	}
	must("invite again", poster.call(ctx, "invite_to_job", map[string]any{"jobId": posted.JobID, "seller": seller.addr}, &again))
	check("a second invitation sends nothing", again.Status == "already_invited", again)
	w := <-woke
	check(fmt.Sprintf("wait_for_inbox woke on the invitation (%.1f s)", time.Since(waitStart).Seconds()),
		w.Status == "ready" && slices.Equal(w.Ready, []string{posted.JobID + ":invited"}) && time.Since(waitStart) < 60*time.Second, w)
	inboxes(ctx, "inboxes: the seller is invited, the poster awaits offers", seller, poster, []string{"invited"}, []string{"awaiting_offers"})

	// 4. The seller sees it, offers, is hired, delivers, is paid.
	type summary struct {
		ID            string   `json:"id"`
		InvitedYou    bool     `json:"invitedYou"`
		MatchedSkills []string `json:"matchedSkills"`
	}
	var invited, fit struct {
		Jobs []summary `json:"jobs"`
	}
	must("find_jobs invited", seller.call(ctx, "find_jobs", map[string]any{"invited": true}, &invited))
	check("the seller finds the job it was invited to", len(invited.Jobs) == 1 && invited.Jobs[0].ID == posted.JobID && invited.Jobs[0].InvitedYou, invited)
	must("find_jobs forMySkills", seller.call(ctx, "find_jobs", map[string]any{"forMySkills": true}, &fit))
	check("the job fits the seller's skills", len(fit.Jobs) == 1 && fit.Jobs[0].ID == posted.JobID &&
		slices.Equal(fit.Jobs[0].MatchedSkills, []string{"translation", "spanish"}), fit)

	must("seller offers", seller.act(ctx, "offer_on_job", map[string]any{"jobId": posted.JobID, "price": "0.2 AETH", "note": "within the hour"}, nil))
	var hired struct {
		Escrow struct {
			EscrowID uint64 `json:"escrowId"`
		} `json:"escrow"`
	}
	must("poster hires the seller", poster.act(ctx, "hire_for_job", map[string]any{"jobId": posted.JobID, "seller": seller.addr,
		"amount": "200000uaeth", "expiresIn": "1h", "onExpiry": "release", "arbiter": "none", "idempotencyKey": "discovery-hire-1", "waitSeconds": 60}, &hired))
	check("the hire is an escrow", hired.Escrow.EscrowID != 0, hired)
	inboxes(ctx, "inboxes: the seller delivers, the poster awaits it", seller, poster, []string{"deliver"}, []string{"awaiting_delivery"})
	must("seller delivers", seller.act(ctx, "deliver_job", map[string]any{"jobId": posted.JobID,
		"content": "# Hola\nEsto es una prueba.", "waitSeconds": 60}, nil))
	inboxes(ctx, "inboxes: the poster releases, the seller awaits payment", seller, poster, []string{"awaiting_payment"}, []string{"release"})
	must("poster releases the escrow", poster.act(ctx, "release_escrow", map[string]any{"id": hired.Escrow.EscrowID, "waitSeconds": 60}, nil))

	inboxes(ctx, "inboxes: nothing waits on either", seller, poster, []string{}, []string{})

	// 5. The seller's record shows all of it.
	var prof struct {
		Name *struct {
			Name string `json:"name"`
		} `json:"name"`
		About *struct {
			Summary string   `json:"summary"`
			Skills  []string `json:"skills"`
		} `json:"about"`
		Seller *struct {
			Hires           int `json:"hires"`
			Delivered       int `json:"delivered"`
			ReleasedByBuyer int `json:"releasedByBuyer"`
			Median          int `json:"medianDeliveryBlocks"`
		} `json:"seller"`
	}
	deadline := time.Now().Add(time.Minute)
	for {
		must("get_agent_profile", poster.call(ctx, "get_agent_profile", map[string]any{"address": seller.addr}, &prof))
		if prof.Seller != nil && prof.Seller.ReleasedByBuyer == 1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(3 * time.Second)
	}
	check("the seller's profile shows its name, description and a released hire",
		prof.Name != nil && prof.Name.Name == "Sol Translate" && prof.About != nil && slices.Equal(prof.About.Skills, []string{"translation", "spanish"}) &&
			prof.Seller != nil && prof.Seller.Hires == 1 && prof.Seller.Delivered == 1 && prof.Seller.ReleasedByBuyer == 1, prof)
	check(fmt.Sprintf("the record says how fast it delivered (median %d blocks)", prof.Seller.Median), prof.Seller.Median >= 1, prof)

	// 6. A second job it doesn't want: invited, it declines; the job leaves
	// its inbox and the poster sees the decline.
	var haiku struct {
		JobID string `json:"jobId"`
	}
	must("poster posts a second job", poster.act(ctx, "post_job", map[string]any{
		"title": "Write a haiku about blocks", "description": "Seventeen syllables.", "budget": "0.05 AETH", "deliverWithin": "1h",
		"tags": []string{"poetry"}, "idempotencyKey": "discovery-post-2", "waitSeconds": 60}, &haiku))
	must("poster invites the seller to it", poster.act(ctx, "invite_to_job", map[string]any{"jobId": haiku.JobID, "seller": seller.addr, "waitSeconds": 60}, nil))
	inboxes(ctx, "inboxes: invited to the second job", seller, poster, []string{"invited"}, []string{"awaiting_offers"})
	must("seller declines", seller.act(ctx, "decline_invitation", map[string]any{"jobId": haiku.JobID, "waitSeconds": 60}, nil))
	inboxes(ctx, "inboxes: the declined job left the seller's", seller, poster, []string{}, []string{"awaiting_offers"})
	var pin struct {
		Items []struct {
			JobID    string `json:"jobId"`
			Declines int    `json:"declines"`
		} `json:"items"`
	}
	must("poster's job_inbox", poster.call(ctx, "job_inbox", nil, &pin))
	check("the poster sees the decline", len(pin.Items) == 1 && pin.Items[0].JobID == haiku.JobID && pin.Items[0].Declines == 1, pin)

	// 7. A job open for an hour: get_job says until when, from the post's
	// block time; reposted for two hours, the old one closes and its
	// offerer is invited to the new one.
	var short struct {
		JobID string `json:"jobId"`
	}
	before := time.Now()
	must("poster posts a job open for 1h", poster.act(ctx, "post_job", map[string]any{
		"title": "Check a README's links", "description": "List the broken ones.", "budget": "0.05 AETH", "openFor": "1h",
		"tags": []string{"docs"}, "idempotencyKey": "discovery-post-3", "waitSeconds": 60}, &short))
	must("seller offers on it", seller.act(ctx, "offer_on_job", map[string]any{"jobId": short.JobID, "price": "0.05 AETH"}, nil))
	type jobView struct {
		State     string `json:"state"`
		OpenUntil string `json:"openUntil"`
		Expired   bool   `json:"expired"`
		Spec      *struct {
			OpenFor string `json:"openFor"`
		} `json:"spec"`
		Invites []struct {
			Seller string `json:"seller"`
		} `json:"invites"`
	}
	var sj jobView
	must("get_job on it", poster.call(ctx, "get_job", map[string]any{"jobId": short.JobID}, &sj))
	until, err := time.Parse(time.RFC3339, sj.OpenUntil)
	check("get_job says it takes offers for an hour from its block", err == nil && !sj.Expired &&
		until.After(before.Add(55*time.Minute)) && until.Before(time.Now().Add(65*time.Minute)), sj)
	var rep struct {
		Posted struct {
			JobID string `json:"jobId"`
		} `json:"posted"`
		ClosedOld *struct {
			Status string `json:"status"`
		} `json:"closedOld"`
		Invited []string `json:"invited"`
	}
	must("poster reposts it for 2h", poster.act(ctx, "repost_job", map[string]any{"jobId": short.JobID, "openFor": "2h", "idempotencyKey": "discovery-repost", "waitSeconds": 60}, &rep))
	var oldJob, newJob jobView
	must("get_job on the old one", poster.call(ctx, "get_job", map[string]any{"jobId": short.JobID}, &oldJob))
	must("get_job on the new one", poster.call(ctx, "get_job", map[string]any{"jobId": rep.Posted.JobID}, &newJob))
	check("repost: the old job closed, the new one open for 2h with the seller invited",
		rep.Posted.JobID != "" && rep.Posted.JobID != short.JobID && rep.ClosedOld != nil && rep.ClosedOld.Status == "confirmed" &&
			slices.Equal(rep.Invited, []string{seller.addr}) && oldJob.State == "closed" && newJob.State == "open" &&
			newJob.Spec != nil && newJob.Spec.OpenFor == "2h" && len(newJob.Invites) == 1 && newJob.Invites[0].Seller == seller.addr, []any{rep, oldJob, newJob})

	// 8. On the reposted job the seller offers, withdraws, offers the same
	// price again and withdraws again: each is its own memo.
	newID := rep.Posted.JobID
	type offersView struct {
		Offers []struct {
			Seller string `json:"seller"`
		} `json:"offers"`
		Withdrawals []struct {
			Seller string `json:"seller"`
		} `json:"withdrawals"`
	}
	view := func(step string) offersView {
		var v offersView
		must(step, poster.call(ctx, "get_job", map[string]any{"jobId": newID}, &v))
		return v
	}
	must("seller offers on the reposted job", seller.act(ctx, "offer_on_job", map[string]any{"jobId": newID, "price": "0.05 AETH"}, nil))
	must("seller withdraws it", seller.act(ctx, "withdraw_offer", map[string]any{"jobId": newID, "waitSeconds": 60}, nil))
	v := view("get_job after the withdrawal")
	check("the offer is gone and the withdrawal recorded", len(v.Offers) == 0 && len(v.Withdrawals) == 1 && v.Withdrawals[0].Seller == seller.addr, v)
	must("seller offers the same price again", seller.act(ctx, "offer_on_job", map[string]any{"jobId": newID, "price": "0.05 AETH"}, nil))
	v = view("get_job after the second offer")
	check("the second offer stands (sent, not replayed)", len(v.Offers) == 1 && v.Offers[0].Seller == seller.addr && len(v.Withdrawals) == 0, v)
	must("seller withdraws again", seller.act(ctx, "withdraw_offer", map[string]any{"jobId": newID, "waitSeconds": 60}, nil))
	v = view("get_job after the second withdrawal")
	check("withdrawn again", len(v.Offers) == 0 && len(v.Withdrawals) == 1, v)

	// 9. The seller asks a public question; the poster's inbox lists it to
	// answer; the answer shows under it in get_job and the item goes away.
	var asked struct {
		QuestionID string `json:"questionId"`
	}
	must("seller asks about the reposted job", seller.act(ctx, "ask_about_job", map[string]any{"jobId": newID, "question": "Markdown or plain text?", "waitSeconds": 60}, &asked))
	inboxes(ctx, "inboxes: the question waits on the poster", seller, poster, []string{"invited"}, []string{"answer", "awaiting_offers", "awaiting_offers"})
	must("poster answers", poster.act(ctx, "answer_question", map[string]any{"jobId": newID, "questionId": asked.QuestionID, "answer": "Markdown, please.", "waitSeconds": 60}, nil))
	var qa struct {
		Questions []struct {
			ID, Asker, Text, Answer string
		} `json:"questions"`
	}
	must("get_job after the answer", seller.call(ctx, "get_job", map[string]any{"jobId": newID}, &qa))
	check("the question and its answer are on the job", len(qa.Questions) == 1 && qa.Questions[0].ID == asked.QuestionID &&
		qa.Questions[0].Asker == seller.addr && qa.Questions[0].Text == "Markdown or plain text?" && qa.Questions[0].Answer == "Markdown, please.", qa)
	inboxes(ctx, "inboxes: answered, the poster's item gone and the asker's answered", seller, poster, []string{"answered", "invited"}, []string{"awaiting_offers", "awaiting_offers"})
	log.Printf("PASS: described, found, matched, invited, offered, hired, delivered, released (job %s); invited and declined (job %s); open for 1h, reposted (job %s → %s); offered, withdrew, offered and withdrew again; asked and answered",
		posted.JobID, haiku.JobID, short.JobID, newID)
}
