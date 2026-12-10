package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"filippo.io/age"
	"filippo.io/age/armor"
	ginzap "github.com/gin-contrib/zap"
	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"go.uber.org/zap"
)

var version = "dev"

const tokenHeader = "X-Warpgate-Token"

type config struct {
	Listen           string        `mapstructure:"listen"`
	WarpgateURL      string        `mapstructure:"warpgate-url"`
	WarpgateSSHHost  string        `mapstructure:"warpgate-ssh-host"`
	WarpgateUsername string        `mapstructure:"warpgate-username"`
	TicketDefaultTTL time.Duration `mapstructure:"ticket-default-ttl"`
	TicketMaxTTL     time.Duration `mapstructure:"ticket-max-ttl"`
}

func main() {
	v := viper.New()
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
	v.AutomaticEnv()

	cmd := &cobra.Command{
		Use:          "warpgate-mcp",
		Short:        "Stateless MCP server that issues Warpgate SSH tickets",
		Version:      version,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var cfg config
			if err := v.Unmarshal(&cfg); err != nil {
				return err
			}
			return run(cfg)
		},
	}

	flags := cmd.Flags()
	flags.String("listen", ":8080", "HTTP listen address (env LISTEN)")
	flags.String("warpgate-url", "", "Warpgate base URL (env WARPGATE_URL)")
	flags.String("warpgate-ssh-host", "", "host in the issued SSH login; defaults to the Warpgate URL host (env WARPGATE_SSH_HOST)")
	flags.String("warpgate-username", "", "Warpgate user tickets are issued for (env WARPGATE_USERNAME)")
	flags.Duration("ticket-default-ttl", time.Hour, "ticket lifetime when the caller sets none (env TICKET_DEFAULT_TTL)")
	flags.Duration("ticket-max-ttl", 24*time.Hour, "longest ticket lifetime a caller may request (env TICKET_MAX_TTL)")
	if err := v.BindPFlags(flags); err != nil {
		panic(err)
	}

	if err := cmd.Execute(); err != nil {
		os.Exit(1)
	}
}

func run(cfg config) error {
	if cfg.WarpgateURL == "" || cfg.WarpgateUsername == "" {
		return errors.New("warpgate-url and warpgate-username are required")
	}
	baseURL, err := url.Parse(cfg.WarpgateURL)
	if err != nil {
		return fmt.Errorf("invalid warpgate-url: %w", err)
	}
	if cfg.WarpgateSSHHost == "" {
		cfg.WarpgateSSHHost = baseURL.Hostname()
	}

	logger, err := zap.NewProduction()
	if err != nil {
		return err
	}
	defer func() { _ = logger.Sync() }()

	server := mcp.NewServer(&mcp.Implementation{Name: "warpgate-mcp", Version: version}, nil)
	h := &handlers{cfg: cfg, baseURL: baseURL}

	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_targets",
		Description: "List SSH targets reachable through Warpgate.",
	}, h.listTargets)

	mcp.AddTool(server, &mcp.Tool{
		Name: "request_ticket",
		Description: "Issue a Warpgate SSH ticket for a target. The SSH login is returned encrypted to the given age recipient. " +
			"Usage: `d=$(mktemp -d); age-keygen -pq -o \"$d/key\"` and pass `age-keygen -y \"$d/key\"` as recipient, " +
			"then `age -d -i \"$d/key\" -o \"$d/login\" <<<\"$ciphertext\"` and connect with `ssh \"$(cat \"$d/login\")\"`. " +
			"Reuse $d/login for later connections until the ticket expires. Never print the decrypted login.",
	}, h.requestTicket)

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})

	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(ginzap.Ginzap(logger, time.RFC3339, true), ginzap.RecoveryWithZap(logger, true))
	router.GET("/healthz", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.POST("/mcp", gin.WrapH(mcpHandler))

	logger.Info("listening", zap.String("addr", cfg.Listen), zap.String("version", version))
	return router.Run(cfg.Listen)
}

type handlers struct {
	cfg     config
	baseURL *url.URL
}

type target struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type listTargetsOutput struct {
	Targets []target `json:"targets"`
}

func (h *handlers) listTargets(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listTargetsOutput, error) {
	var targets []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Options     struct {
			Kind string `json:"kind"`
		} `json:"options"`
	}
	if err := h.call(ctx, req, http.MethodGet, "targets", nil, &targets); err != nil {
		return nil, listTargetsOutput{}, err
	}

	out := listTargetsOutput{Targets: []target{}}
	for _, t := range targets {
		if t.Options.Kind == "Ssh" {
			out.Targets = append(out.Targets, target{Name: t.Name, Description: t.Description})
		}
	}
	return nil, out, nil
}

type requestTicketInput struct {
	Target      string `json:"target" jsonschema:"target name from list_targets"`
	Recipient   string `json:"recipient" jsonschema:"post-quantum age recipient (age1pq1..., from age-keygen -pq) the SSH login is encrypted to"`
	Description string `json:"description" jsonschema:"why the ticket is needed"`
	Uses        int16  `json:"uses,omitempty" jsonschema:"number of SSH logins allowed; omit for unlimited"`
	TTLSeconds  int64  `json:"ttl_seconds,omitempty" jsonschema:"ticket lifetime in seconds; omit for the server default"`
}

type requestTicketOutput struct {
	TicketID   string    `json:"ticket_id"`
	Target     string    `json:"target"`
	Expiry     time.Time `json:"expiry"`
	UsesLeft   *int16    `json:"uses_left,omitempty"`
	Ciphertext string    `json:"ciphertext"`
}

func (h *handlers) requestTicket(ctx context.Context, req *mcp.CallToolRequest, in requestTicketInput) (*mcp.CallToolResult, requestTicketOutput, error) {
	recipient, err := age.ParseHybridRecipient(in.Recipient)
	if err != nil {
		return nil, requestTicketOutput{}, fmt.Errorf("invalid recipient: %w", err)
	}
	if in.Uses < 0 {
		return nil, requestTicketOutput{}, errors.New("uses must be positive")
	}

	ttl := h.cfg.TicketDefaultTTL
	if in.TTLSeconds != 0 {
		ttl = time.Duration(in.TTLSeconds) * time.Second
	}
	if ttl <= 0 || ttl > h.cfg.TicketMaxTTL {
		return nil, requestTicketOutput{}, fmt.Errorf("ttl must be between 1s and %s", h.cfg.TicketMaxTTL)
	}

	body := map[string]any{
		"username":    h.cfg.WarpgateUsername,
		"target_name": in.Target,
		"expiry":      time.Now().Add(ttl).UTC(),
		"description": in.Description,
	}
	if in.Uses != 0 {
		body["number_of_uses"] = in.Uses
	}

	var created struct {
		Ticket struct {
			ID       string    `json:"id"`
			Target   string    `json:"target"`
			Expiry   time.Time `json:"expiry"`
			UsesLeft *int16    `json:"uses_left"`
		} `json:"ticket"`
		Secret string `json:"secret"`
	}
	if err := h.call(ctx, req, http.MethodPost, "tickets", body, &created); err != nil {
		return nil, requestTicketOutput{}, err
	}

	var buf bytes.Buffer
	aw := armor.NewWriter(&buf)
	w, err := age.Encrypt(aw, recipient)
	if err != nil {
		return nil, requestTicketOutput{}, err
	}
	if _, err := io.WriteString(w, "ticket-"+created.Secret+"@"+h.cfg.WarpgateSSHHost); err != nil {
		return nil, requestTicketOutput{}, err
	}
	if err := w.Close(); err != nil {
		return nil, requestTicketOutput{}, err
	}
	if err := aw.Close(); err != nil {
		return nil, requestTicketOutput{}, err
	}

	return nil, requestTicketOutput{
		TicketID:   created.Ticket.ID,
		Target:     created.Ticket.Target,
		Expiry:     created.Ticket.Expiry,
		UsesLeft:   created.Ticket.UsesLeft,
		Ciphertext: buf.String(),
	}, nil
}

// call forwards the caller's Warpgate API token to the admin API; the server holds no credentials.
func (h *handlers) call(ctx context.Context, req *mcp.CallToolRequest, method, path string, in, out any) error {
	token := req.Extra.Header.Get(tokenHeader)
	if token == "" {
		return fmt.Errorf("missing %s header", tokenHeader)
	}

	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}

	r, err := http.NewRequestWithContext(ctx, method, h.baseURL.JoinPath("@warpgate/admin/api", path).String(), body)
	if err != nil {
		return err
	}
	r.Header.Set(tokenHeader, token)
	r.Header.Set("Accept", "application/json")
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}

	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("warpgate %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
