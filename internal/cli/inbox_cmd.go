package cli

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/server"
	"github.com/spf13/cobra"
)

const (
	spaceCommentsPathBase = "/api/v1/spaces/pending/"
	inboxPath             = "/api/v1/inbox"
)

func newInboxCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("inbox", "List unified pending reviews")
	cmd.AddCommand(newInboxListCmd(rt))
	return cmd
}

func newInboxListCmd(rt *Runtime) *cobra.Command {
	var space, entity, kind string
	var limit int
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List pending reviews across governed spaces",
		Args:  noPositionalArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			query := url.Values{}
			if space != "" {
				query.Set("space", space)
			}
			if entity != "" {
				query.Set("entity_id", entity)
			}
			if kind != "" {
				query.Set("kind", kind)
			}
			if cmd.Flags().Changed("limit") {
				query.Set("limit", strconv.Itoa(limit))
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp server.InboxResp
			if err := client.DoJSON(cmd.Context(), http.MethodGet, inboxPath, query, nil, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&space, "space", "", "filter by space path")
	flags.StringVar(&entity, "entity", "", "filter by entity id")
	flags.StringVar(&kind, "kind", "", "filter by inbox kind")
	flags.IntVar(&limit, "limit", 0, "maximum number of items")
	return cmd
}

func newSpacePendingCommentCmd(rt *Runtime) *cobra.Command {
	pending := newGroupCommand("pending", "Review pending space revisions")
	comment := newGroupCommand("comment", "Manage inline review comments")
	comment.AddCommand(
		newSpaceCommentListCmd(rt),
		newSpaceCommentAddCmd(rt),
		newSpaceCommentResolveCmd(rt),
	)
	pending.AddCommand(comment)
	return pending
}

func spaceCommentsRoute(pendingID string) string {
	return spaceCommentsPathBase + url.PathEscape(pendingID) + "/comments"
}

func newSpaceCommentListCmd(rt *Runtime) *cobra.Command {
	var targetKind string
	cmd := &cobra.Command{
		Use:   "list <space-path> <pending-id>",
		Short: "List inline comments for a pending revision",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := url.Values{"space": {args[0]}}
			if cmd.Flags().Changed("target-kind") {
				query.Set("target_kind", targetKind)
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp server.CommentsResp
			if err := client.DoJSON(cmd.Context(), http.MethodGet, spaceCommentsRoute(args[1]), query, nil, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	cmd.Flags().StringVar(&targetKind, "target-kind", "", "comment target kind (SPACE_PENDING or WIKI_PROPOSAL; default SPACE_PENDING)")
	return cmd
}

func newSpaceCommentAddCmd(rt *Runtime) *cobra.Command {
	var body, anchor, parent, targetKind string
	cmd := &cobra.Command{
		Use:   "add <space-path> <pending-id>",
		Short: "Add an inline comment to a pending revision",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(body) == "" {
				return usageError("--body must not be blank")
			}
			req := server.CommentAddReq{
				SpacePath:       args[0],
				ParentCommentID: parent,
				AnchorRef:       anchor,
				Body:            body,
			}
			if cmd.Flags().Changed("target-kind") {
				req.TargetKind = collab.CommentTargetKind(targetKind)
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var resp collab.ReviewComment
			if err := client.DoJSON(cmd.Context(), http.MethodPost, spaceCommentsRoute(args[1]), nil, req, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	flags := cmd.Flags()
	flags.StringVar(&body, "body", "", "comment body (required)")
	flags.StringVar(&anchor, "anchor", "", "anchor reference for the comment")
	flags.StringVar(&parent, "parent", "", "parent comment id for replies")
	flags.StringVar(&targetKind, "target-kind", "", "comment target kind (SPACE_PENDING or WIKI_PROPOSAL; default SPACE_PENDING)")
	return cmd
}

func newSpaceCommentResolveCmd(rt *Runtime) *cobra.Command {
	var resolved bool
	var targetKind string
	cmd := &cobra.Command{
		Use:   "resolve <space-path> <pending-id> <comment-id>",
		Short: "Resolve or reopen an inline comment",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !cmd.Flags().Changed("resolved") {
				return usageError("--resolved is required")
			}
			req := server.CommentResolveReq{SpacePath: args[0], Resolved: resolved}
			if cmd.Flags().Changed("target-kind") {
				req.TargetKind = collab.CommentTargetKind(targetKind)
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			path := spaceCommentsRoute(args[1]) + "/" + url.PathEscape(args[2]) + "/resolve"
			var resp collab.ReviewComment
			if err := client.DoJSON(cmd.Context(), http.MethodPost, path, nil, req, &resp); err != nil {
				return err
			}
			return writeJSONOutput(cmd, resp)
		},
	}
	cmd.Flags().BoolVar(&resolved, "resolved", false, "mark the comment resolved (true) or reopen it (false)")
	cmd.Flags().StringVar(&targetKind, "target-kind", "", "comment target kind (SPACE_PENDING or WIKI_PROPOSAL; default SPACE_PENDING)")
	return cmd
}
