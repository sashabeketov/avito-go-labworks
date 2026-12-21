package listpositions

import (
	"errors"
	"fmt"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
	"github.com/sashabeketov/avito-go-labworks/internal/domain/vobject"
	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
)

func TestListPositions(t *testing.T) {
	tripID := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	from := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	to := from.Add(15 * time.Minute)
	recordedAt := from.Add(time.Minute)
	filter := model.PositionFilter{From: &from, To: &to, Limit: 5}
	request := &tripv1.ListPositionsRequest{
		TripId: tripID.String(), From: timestamppb.New(from),
		To: timestamppb.New(to), Limit: 5,
	}
	positions := []model.TripPosition{
		{ID: 1, TripID: tripID, Coordinates: vobject.Coordinates{Latitude: 59.9, Longitude: 30.3}, RecordedAt: recordedAt},
	}

	tests := []struct {
		name        string
		setup       func(ctrl *gomock.Controller) *Handler
		request     *tripv1.ListPositionsRequest
		want        *tripv1.ListPositionsResponse
		wantCode    codes.Code
		wantMessage string
	}{
		{
			name: "filtered route returned",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					ExecuteFiltered(gomock.Any(), tripID, filter).
					Return(positions, nil)
				return New(useCase)
			},
			request: request,
			want: &tripv1.ListPositionsResponse{
				Positions: []*tripv1.Position{
					{
						Id: 1, TripId: tripID.String(),
						Coordinates: &tripv1.Coordinates{Latitude: 59.9, Longitude: 30.3},
						RecordedAt:  timestamppb.New(recordedAt),
					},
				},
			},
			wantCode: codes.OK,
		},
		{
			name: "usecase validation error",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					ExecuteFiltered(gomock.Any(), tripID, filter).
					Return(nil, fmt.Errorf("validate trip: %w", trip.ErrInvalidTrip))
				return New(useCase)
			},
			request:     request,
			wantCode:    codes.InvalidArgument,
			wantMessage: "invalid trip request",
		},
		{
			name: "trip not found",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					ExecuteFiltered(gomock.Any(), tripID, filter).
					Return(nil, fmt.Errorf("read trip: %w", trip.ErrTripNotFound))
				return New(useCase)
			},
			request:     request,
			wantCode:    codes.NotFound,
			wantMessage: "trip not found",
		},
		{
			name: "trip already completed",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					ExecuteFiltered(gomock.Any(), tripID, filter).
					Return(nil, fmt.Errorf("change trip: %w", trip.ErrTripAlreadyCompleted))
				return New(useCase)
			},
			request:     request,
			wantCode:    codes.FailedPrecondition,
			wantMessage: "trip already completed",
		},
		{
			name: "driver already has an active trip",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					ExecuteFiltered(gomock.Any(), tripID, filter).
					Return(nil, fmt.Errorf("create trip: %w", trip.ErrDriverHasActiveTrip))
				return New(useCase)
			},
			request:     request,
			wantCode:    codes.AlreadyExists,
			wantMessage: "driver already has an active trip",
		},
		{
			name: "unexpected usecase error",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					ExecuteFiltered(gomock.Any(), tripID, filter).
					Return(nil, errors.New("private database detail"))
				return New(useCase)
			},
			request:     request,
			wantCode:    codes.Internal,
			wantMessage: "internal server error",
		},
		{
			name: "invalid from timestamp",
			setup: func(ctrl *gomock.Controller) *Handler {
				return New(NewMockuseCase(ctrl))
			},
			request: &tripv1.ListPositionsRequest{
				TripId: tripID.String(), From: &timestamppb.Timestamp{Nanos: -1},
			},
			wantCode:    codes.InvalidArgument,
			wantMessage: "invalid from: must be a valid timestamp",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			handler := tt.setup(ctrl)

			response, err := handler.ListPositions(t.Context(), tt.request)

			require.Equal(t, tt.wantCode, status.Code(err))
			require.Equal(t, tt.wantMessage, status.Convert(err).Message())
			require.True(t, proto.Equal(tt.want, response), "got %v, want %v", response, tt.want)
		})
	}
}
