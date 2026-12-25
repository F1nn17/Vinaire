package api

import "github.com/f1nn17/vinaire/backend/internal/api/respond"

// The answers are written by internal/api/respond, which the areas split off this package use too; these names keep the
// handlers (and their tests) reading as before.
const clusterDidNotAnswer = respond.ClusterDidNotAnswer

var (
	respondJSON      = respond.JSON
	respondError     = respond.Error
	respondK8sError  = respond.K8sError
	forbiddenMessage = respond.ForbiddenMessage
	statusMessage    = respond.StatusMessage
)
