package http

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"my-project/infrastructure/clients/youtube"
	"my-project/infrastructure/configuration"

	"my-project/domain/dto"
	"my-project/domain/repository"
	"my-project/usecase"

	"github.com/gin-gonic/gin"
)

// IYouTubeHandler defines the interface for YouTube HTTP handlers
type IYouTubeHandler interface {
	// Video operations
	GetMyVideos(ctx *gin.Context)
	// GetMyVideosActiveAccount uses the per-user active YouTubeAccount token (if multi-account provisioning) bypassing global client.
	GetMyVideosActiveAccount(ctx *gin.Context)
	SyncMyVideos(ctx *gin.Context)
	GetVideoDetails(ctx *gin.Context)
	UploadVideo(ctx *gin.Context)
	UpdateVideo(ctx *gin.Context)
	SearchVideos(ctx *gin.Context)

	// Comment operations
	GetVideoComments(ctx *gin.Context)
	// (Future) GetCommentReplies could provide paginated replies for a given parent comment
	AddComment(ctx *gin.Context)
	UpdateComment(ctx *gin.Context)
	DeleteComment(ctx *gin.Context)

	// Like operations
	LikeVideo(ctx *gin.Context)
	DislikeVideo(ctx *gin.Context)
	RemoveVideoRating(ctx *gin.Context)
	ToggleCommentLike(ctx *gin.Context)
	ToggleCommentHeart(ctx *gin.Context)

	// Channel operations
	GetMyChannel(ctx *gin.Context)
	GetChannelDetails(ctx *gin.Context)

	// Playlist operations
	GetMyPlaylists(ctx *gin.Context)
	CreatePlaylist(ctx *gin.Context)

	// Dashboard summary
	GetDashboardSummary(ctx *gin.Context)
}

// YouTubeHandler implements the YouTube HTTP handlers
type YouTubeHandler struct {
	youtubeUseCase usecase.IYouTubeUseCase
	// accountRepo enables per-user active account token usage (optional)
	accountRepo repository.IYouTubeAccountRepository
}

// NewYouTubeHandler creates a new YouTube handler instance
func NewYouTubeHandler(youtubeUseCase usecase.IYouTubeUseCase) IYouTubeHandler {
	return &YouTubeHandler{youtubeUseCase: youtubeUseCase}
}

// NewYouTubeHandlerWithAccounts creates a handler aware of multi-account repository
func NewYouTubeHandlerWithAccounts(youtubeUseCase usecase.IYouTubeUseCase, acctRepo repository.IYouTubeAccountRepository) IYouTubeHandler {
	return &YouTubeHandler{youtubeUseCase: youtubeUseCase, accountRepo: acctRepo}
}

// GetMyVideosActiveAccount handles GET /api/youtube/videos/active
// It expects middleware to have populated user_id and the active account
// will be resolved via the account CRUD repository (future enhancement).
// For now it simply delegates to GetMyVideos with source=youtube forcing
// a live fetch, serving as a distinct endpoint for FE to target multi-account testing.
func (h *YouTubeHandler) GetMyVideosActiveAccount(ctx *gin.Context) {
	// If no account repo wired yet, fall back to existing behavior
	if h.accountRepo == nil {
		ctx.Request.URL.RawQuery = ctx.Request.URL.RawQuery + "&source=youtube"
		h.GetMyVideos(ctx)
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	acc, err := h.accountRepo.GetActiveByUserID(ctx.Request.Context(), userID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to resolve active account", "message": err.Error()})
		return
	}
	if acc == nil {
		ctx.JSON(http.StatusNotFound, gin.H{"error": "no active youtube account"})
		return
	}
	// Build a per-account transient client by cloning base client's oauth config
	// Attempt to access underlying concrete YouTube client by duck-typing common methods we need.
	// We only require CloneForAccount + AccessToken + TokenExpiry + GetMyVideos + channelID field.
	baseCtx := ctx.Request.Context()
	// First try: if use case concrete type, get repository directly
	var underlying repository.IYouTube
	if ucConcrete, ok := h.youtubeUseCase.(interface{ Repository() repository.IYouTube }); ok {
		underlying = ucConcrete.Repository()
	}
	if underlying == nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "underlying youtube repository unavailable"})
		return
	}
	// Direct assertion to struct providing CloneForAccount
	clientImpl, ok := underlying.(interface {
		CloneForAccount(context.Context, string, string, string) (*youtube.Client, error)
	})
	if !ok {
		// underlying might be a wrapper: try to fetch a field via interface method Underlying()
		if uw, ok2 := underlying.(interface{ Underlying() repository.IYouTube }); ok2 {
			if inner, ok3 := uw.Underlying().(interface {
				CloneForAccount(context.Context, string, string, string) (*youtube.Client, error)
			}); ok3 {
				clientImpl = inner
				ok = true
			}
		}
	}
	var clonedClient *youtube.Client
	if ok && clientImpl != nil {
		// Preferred path: clone from underlying client to reuse HTTP setup
		c, err := clientImpl.CloneForAccount(baseCtx, acc.ChannelID, acc.AccessToken, acc.RefreshToken)
		if err != nil {
			// proceed to fallback below
		} else {
			clonedClient = c
		}
	}
	if clonedClient == nil {
		// Fallback: construct a fresh client using global OAuth config + account tokens
		cfg, _ := configuration.GetYouTubeConfig()
		if cfg == nil || cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.RedirectURL == "" {
			ctx.JSON(http.StatusInternalServerError, gin.H{"error": "youtube client does not support per-account clone and oauth config unavailable"})
			return
		}
		yc := &youtube.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.RedirectURL,
			AccessToken:  acc.AccessToken,
			RefreshToken: acc.RefreshToken,
			ChannelID:    acc.ChannelID,
		}
		repo, err := youtube.NewYouTubeClient(baseCtx, yc)
		if err != nil {
			ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to init per-account youtube client", "message": err.Error()})
			return
		}
		if c, ok2 := repo.(*youtube.Client); ok2 {
			clonedClient = c
		} else {
			ctx.JSON(http.StatusInternalServerError, gin.H{"error": "unexpected youtube client type"})
			return
		}
	}
	// Prepare request DTO (reuse parsing in GetMyVideos by duplicating minimal logic here to avoid mutating URL)
	req := &dto.YouTubeVideoListRequest{}
	if mr := ctx.Query("max_results"); mr != "" {
		if v, e := strconv.ParseInt(mr, 10, 64); e == nil {
			req.MaxResults = v
		}
	}
	if req.MaxResults == 0 {
		req.MaxResults = 25
	}
	req.PageToken = ctx.Query("page_token")
	if req.PageToken == "" {
		req.PageToken = ctx.Query("pageToken")
	}
	req.Order = ctx.Query("order")
	req.Q = ctx.Query("q")
	publishedAfter := ctx.Query("published_after")
	if publishedAfter == "" {
		publishedAfter = ctx.Query("publishedAfter")
	}
	req.PublishedAfter = publishedAfter
	publishedBefore := ctx.Query("published_before")
	if publishedBefore == "" {
		publishedBefore = ctx.Query("publishedBefore")
	}
	req.PublishedBefore = publishedBefore
	// Force channel ID to cloned client's channel (discovery may have populated) if not explicitly provided
	if cid := ctx.Query("channel_id"); cid != "" {
		req.ChannelID = cid
	} else if cid = ctx.Query("channelId"); cid != "" {
		req.ChannelID = cid
	} else if clonedClient != nil {
		req.ChannelID = clonedClient.ChannelID()
	}

	// Call directly on cloned client (bypassing cache/persistence repo wrappers) for raw data
	acctCtx := baseCtx
	resp, err := clonedClient.GetMyVideos(acctCtx, req)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch videos for active account", "message": err.Error()})
		return
	}

	// Detect refresh (access token changed) or channel discovery; persist if changed
	updated := false
	if clonedClient.AccessToken() != "" && clonedClient.AccessToken() != acc.AccessToken {
		acc.AccessToken = clonedClient.AccessToken()
		acc.TokenExpiry = clonedClient.TokenExpiry()
		updated = true
	}
	if acc.ChannelID == "" && clonedClient.ChannelID() != "" {
		acc.ChannelID = clonedClient.ChannelID()
		updated = true
	}
	if updated {
		acc.UpdatedAt = time.Now()
		if err := h.accountRepo.UpdateAccount(acctCtx, acc); err != nil {
			// non-fatal; return data anyway
		}
	}
	ctx.JSON(http.StatusOK, gin.H{"success": true, "data": resp, "account_id": acc.AccountID, "channel_id": acc.ChannelID, "source": "youtube-per-account"})
}

// GetMyVideos handles GET /api/youtube/videos
func (h *YouTubeHandler) GetMyVideos(ctx *gin.Context) {
	req := &dto.YouTubeVideoListRequest{}

	// Support both snake_case and camelCase query params from frontend
	maxResultsRaw := ctx.Query("max_results")
	if maxResultsRaw == "" {
		maxResultsRaw = ctx.Query("maxResults")
	}
	if maxResultsRaw != "" {
		if val, err := strconv.ParseInt(maxResultsRaw, 10, 64); err == nil {
			req.MaxResults = val
		}
	}
	// DB pagination support
	page := 1
	if p := ctx.Query("page"); p != "" {
		if v, err := strconv.Atoi(p); err == nil && v > 0 {
			page = v
		}
	}
	pageSize := 0
	if ps := ctx.Query("pageSize"); ps != "" {
		if v, err := strconv.Atoi(ps); err == nil && v > 0 {
			pageSize = v
		}
	}
	pageToken := ctx.Query("page_token")
	if pageToken == "" {
		pageToken = ctx.Query("pageToken")
	}
	req.PageToken = pageToken
	req.Order = ctx.Query("order")
	req.Q = ctx.Query("q")
	publishedAfter := ctx.Query("published_after")
	if publishedAfter == "" {
		publishedAfter = ctx.Query("publishedAfter")
	}
	req.PublishedAfter = publishedAfter
	publishedBefore := ctx.Query("published_before")
	if publishedBefore == "" {
		publishedBefore = ctx.Query("publishedBefore")
	}
	req.PublishedBefore = publishedBefore
	channelID := ctx.Query("channel_id")
	if channelID == "" {
		channelID = ctx.Query("channelId")
	}
	req.ChannelID = channelID

	// Default to DB cache unless explicitly asking YouTube
	source := ctx.Query("source")
	if source == "youtube" {
		response, err := h.youtubeUseCase.GetMyVideos(ctx.Request.Context(), req)
		if err != nil {
			// Provide fallback mock data so FE can still render something and display error
			ctx.JSON(http.StatusInternalServerError, gin.H{
				"error":   "Failed to get videos",
				"message": err.Error(),
				"data": []gin.H{
					{"id": "mock-error-1", "title": "YouTube fetch failed", "description": err.Error()},
				},
			})
			return
		}
		ctx.JSON(http.StatusOK, gin.H{"success": true, "data": response})
		return
	}

	// DB path
	response, err := h.youtubeUseCase.ListVideosFromDB(ctx.Request.Context(), page, pageSize)
	if err != nil {
		// If DB cache is unavailable (e.g., running MSSQL-only), try fetching from YouTube API instead
		apiResp, apiErr := h.youtubeUseCase.GetMyVideos(ctx.Request.Context(), req)
		if apiErr == nil {
			ctx.JSON(http.StatusOK, gin.H{"success": true, "data": apiResp, "source": "youtube"})
			return
		}
		// Provide fallback mock data so FE can still render something and display error
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to get videos",
			"message": err.Error(),
			"data": []gin.H{
				{"id": "mock-error-1", "title": "YouTube fetch failed", "description": err.Error()},
			},
		})
		return
	}

	// Force DB-only: return whatever DB has (even if empty) so FE reflects sync state
	ctx.JSON(http.StatusOK, gin.H{"success": true, "data": response, "source": "db"})
}

// SyncMyVideos handles POST /api/youtube/sync
func (h *YouTubeHandler) SyncMyVideos(ctx *gin.Context) {
	req := &dto.YouTubeVideoListRequest{}
	if maxResults := ctx.Query("max_results"); maxResults != "" {
		if val, err := strconv.ParseInt(maxResults, 10, 64); err == nil {
			req.MaxResults = val
		}
	}
	// Optional: full sync across all pages
	if all := ctx.Query("all"); all != "" {
		req.All = strings.EqualFold(all, "true") || all == "1" || strings.EqualFold(all, "yes")
	}
	req.Order = ctx.Query("order")
	count, err := h.youtubeUseCase.SyncMyVideos(ctx.Request.Context(), req)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to sync videos",
			"message": err.Error(),
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"success": true, "synced": count})
}

// GetVideoDetails handles GET /api/youtube/videos/:videoId
func (h *YouTubeHandler) GetVideoDetails(ctx *gin.Context) {
	videoID := ctx.Param("videoId")
	if videoID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Video ID is required",
		})
		return
	}

	forceSync := ctx.Query("forceSync") == "true"

	video, err := h.youtubeUseCase.GetVideoDetailsWithSync(ctx.Request.Context(), videoID, forceSync)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to get video details",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    video,
	})
}

// UploadVideo handles POST /api/youtube/videos/upload
func (h *YouTubeHandler) UploadVideo(ctx *gin.Context) {
	var req dto.YouTubeVideoUploadRequest

	// Parse form data
	req.Title = ctx.PostForm("title")
	req.Description = ctx.PostForm("description")
	req.CategoryID = ctx.PostForm("category_id")
	req.Privacy = ctx.PostForm("privacy")

	// Parse tags (comma-separated)
	if tags := ctx.PostForm("tags"); tags != "" {
		// You might want to implement proper tag parsing here
		req.Tags = []string{tags}
	}

	// Get file
	file, err := ctx.FormFile("file")
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "File is required",
		})
		return
	}
	req.File = file

	// Validate required fields
	if req.Title == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Title is required",
		})
		return
	}

	video, err := h.youtubeUseCase.UploadVideo(ctx.Request.Context(), &req)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to upload video",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusCreated, gin.H{
		"success": true,
		"data":    video,
	})
}

// UpdateVideo handles PATCH /api/youtube/videos/:videoId
func (h *YouTubeHandler) UpdateVideo(ctx *gin.Context) {
	videoID := ctx.Param("videoId")
	if videoID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "Video ID is required"})
		return
	}

	var req dto.YouTubeVideoUpdateRequest
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request format"})
		return
	}

	updated, err := h.youtubeUseCase.UpdateVideo(ctx.Request.Context(), videoID, &req)
	if err != nil {
		status := http.StatusInternalServerError
		msg := err.Error()
		// Map known guidance fragments to status codes
		if strings.Contains(msg, "requires OAuth credentials") {
			status = http.StatusUnauthorized
		} else if strings.Contains(msg, "code 401") {
			status = http.StatusUnauthorized
		} else if strings.Contains(msg, "code 403") {
			status = http.StatusForbidden
		}
		ctx.JSON(status, gin.H{"error": "Failed to update video", "message": msg})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{"success": true, "data": updated})
}

// SearchVideos handles GET /api/youtube/search
func (h *YouTubeHandler) SearchVideos(ctx *gin.Context) {
	req := &dto.YouTubeSearchRequest{}

	// Parse query parameters
	req.Q = ctx.Query("q")
	if req.Q == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Search query (q) is required",
		})
		return
	}

	if maxResults := ctx.Query("max_results"); maxResults != "" {
		if val, err := strconv.ParseInt(maxResults, 10, 64); err == nil {
			req.MaxResults = val
		}
	}

	req.PageToken = ctx.Query("page_token")
	req.Order = ctx.Query("order")
	req.Type = ctx.Query("type")
	req.ChannelID = ctx.Query("channel_id")
	req.PublishedAfter = ctx.Query("published_after")
	req.PublishedBefore = ctx.Query("published_before")
	req.Duration = ctx.Query("duration")
	req.Definition = ctx.Query("definition")

	response, err := h.youtubeUseCase.SearchVideos(ctx.Request.Context(), req)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to search videos",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    response,
	})
}

// GetVideoComments handles GET /api/youtube/videos/:videoId/comments
func (h *YouTubeHandler) GetVideoComments(ctx *gin.Context) {
	videoID := ctx.Param("videoId")
	if videoID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Video ID is required",
		})
		return
	}

	req := &dto.YouTubeCommentListRequest{
		VideoID: videoID,
	}

	// Parse query parameters
	if maxResults := ctx.Query("max_results"); maxResults != "" {
		if val, err := strconv.ParseInt(maxResults, 10, 64); err == nil {
			req.MaxResults = val
		}
	}

	req.PageToken = ctx.Query("page_token")
	req.Order = ctx.Query("order")

	response, err := h.youtubeUseCase.GetVideoComments(ctx.Request.Context(), req)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to get video comments",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    response,
	})
}

// AddComment handles POST /api/youtube/comments
func (h *YouTubeHandler) AddComment(ctx *gin.Context) {
	var req dto.YouTubeCommentRequest

	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Invalid request format",
		})
		return
	}

	comment, err := h.youtubeUseCase.AddComment(ctx.Request.Context(), &req)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to add comment",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusCreated, gin.H{
		"success": true,
		"data":    comment,
	})
}

// UpdateComment handles PUT /api/youtube/comments/:commentId
func (h *YouTubeHandler) UpdateComment(ctx *gin.Context) {
	commentID := ctx.Param("commentId")
	if commentID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Comment ID is required",
		})
		return
	}

	var reqBody struct {
		Text string `json:"text" binding:"required"`
	}

	if err := ctx.ShouldBindJSON(&reqBody); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Invalid request format",
		})
		return
	}

	req := &dto.YouTubeCommentUpdateRequest{
		CommentID: commentID,
		Text:      reqBody.Text,
	}

	comment, err := h.youtubeUseCase.UpdateComment(ctx.Request.Context(), req)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to update comment",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    comment,
	})
}

// DeleteComment handles DELETE /api/youtube/comments/:commentId
func (h *YouTubeHandler) DeleteComment(ctx *gin.Context) {
	commentID := ctx.Param("commentId")
	if commentID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Comment ID is required",
		})
		return
	}

	err := h.youtubeUseCase.DeleteComment(ctx.Request.Context(), commentID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to delete comment",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Comment deleted successfully",
	})
}

// LikeVideo handles POST /api/youtube/videos/:videoId/like
func (h *YouTubeHandler) LikeVideo(ctx *gin.Context) {
	videoID := ctx.Param("videoId")
	if videoID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Video ID is required",
		})
		return
	}

	err := h.youtubeUseCase.LikeVideo(ctx.Request.Context(), videoID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to like video",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Video liked successfully",
	})
}

// DislikeVideo handles POST /api/youtube/videos/:videoId/dislike
func (h *YouTubeHandler) DislikeVideo(ctx *gin.Context) {
	videoID := ctx.Param("videoId")
	if videoID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Video ID is required",
		})
		return
	}

	err := h.youtubeUseCase.DislikeVideo(ctx.Request.Context(), videoID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to dislike video",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Video disliked successfully",
	})
}

// RemoveVideoRating handles DELETE /api/youtube/videos/:videoId/rating
func (h *YouTubeHandler) RemoveVideoRating(ctx *gin.Context) {
	videoID := ctx.Param("videoId")
	if videoID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Video ID is required",
		})
		return
	}

	err := h.youtubeUseCase.RemoveVideoRating(ctx.Request.Context(), videoID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to remove video rating",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Video rating removed successfully",
	})
}

// ToggleCommentLike handles POST /api/youtube/comments/:commentId/like
func (h *YouTubeHandler) ToggleCommentLike(ctx *gin.Context) {
	commentID := ctx.Param("commentId")
	if commentID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "Comment ID is required"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	liked, err := h.youtubeUseCase.ToggleCommentLike(ctx.Request.Context(), userID, commentID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"liked": liked})
}

// ToggleCommentHeart handles POST /api/youtube/comments/:commentId/heart
func (h *YouTubeHandler) ToggleCommentHeart(ctx *gin.Context) {
	commentID := ctx.Param("commentId")
	if commentID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"error": "Comment ID is required"})
		return
	}
	userID := ctx.GetString("user_id")
	if userID == "" {
		ctx.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	loved, err := h.youtubeUseCase.ToggleCommentHeart(ctx.Request.Context(), userID, commentID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"loved": loved})
}

// GetMyChannel handles GET /api/youtube/channel
func (h *YouTubeHandler) GetMyChannel(ctx *gin.Context) {
	channel, err := h.youtubeUseCase.GetMyChannel(ctx.Request.Context())
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to get channel",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    channel,
	})
}

// GetChannelDetails handles GET /api/youtube/channels/:channelId
func (h *YouTubeHandler) GetChannelDetails(ctx *gin.Context) {
	channelID := ctx.Param("channelId")
	if channelID == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Channel ID is required",
		})
		return
	}

	channel, err := h.youtubeUseCase.GetChannelDetails(ctx.Request.Context(), channelID)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to get channel details",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    channel,
	})
}

// GetMyPlaylists handles GET /api/youtube/playlists
func (h *YouTubeHandler) GetMyPlaylists(ctx *gin.Context) {
	playlists, err := h.youtubeUseCase.GetMyPlaylists(ctx.Request.Context())
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to get playlists",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    playlists,
	})
}

// CreatePlaylist handles POST /api/youtube/playlists
func (h *YouTubeHandler) CreatePlaylist(ctx *gin.Context) {
	var req struct {
		Title       string `json:"title" binding:"required"`
		Description string `json:"description"`
		Privacy     string `json:"privacy"`
	}

	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{
			"error": "Invalid request format",
		})
		return
	}

	playlist, err := h.youtubeUseCase.CreatePlaylist(ctx.Request.Context(), req.Title, req.Description, req.Privacy)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to create playlist",
			"message": err.Error(),
		})
		return
	}

	ctx.JSON(http.StatusCreated, gin.H{
		"success": true,
		"data":    playlist,
	})
}

// GetDashboardSummary handles GET /api/youtube/summary
func (h *YouTubeHandler) GetDashboardSummary(ctx *gin.Context) {
	summary, err := h.youtubeUseCase.DashboardSummary(ctx.Request.Context())
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{
			"error":   "Failed to get dashboard summary",
			"message": err.Error(),
		})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"success": true, "data": summary})
}

// (duplicate toggle handlers removed)
