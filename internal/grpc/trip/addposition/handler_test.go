package addposition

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
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/position/create"
)

func TestAddPosition(t *testing.T) {
	tripID := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	recordedAt := time.Date(2026, 8, 24, 12, 1, 0, 0, time.UTC)
	point := vobject.Coordinates{Latitude: 59.9, Longitude: 30.3}
	request := &tripv1.AddPositionRequest{
		TripId:      tripID.String(),
		Coordinates: &tripv1.Coordinates{Latitude: 59.9, Longitude: 30.3},
		RecordedAt:  timestamppb.New(recordedAt),
	}
	input := createuc.Input{TripID: tripID, Coordinates: point, RecordedAt: recordedAt}
	saved := model.TripPosition{ID: 1, TripID: tripID, Coordinates: point, RecordedAt: recordedAt}

	tests := []struct {
		name        string
		setup       func(ctrl *gomock.Controller) *Handler
		request     *tripv1.AddPositionRequest
		want        *tripv1.Position
		wantCode    codes.Code
		wantMessage string
	}{
		{
			name: "position added",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					Execute(gomock.Any(), input).
					Return(saved, nil)
				return New(useCase)
			},
			request: request,
			want: &tripv1.Position{
				Id: 1, TripId: tripID.String(),
				Coordinates: &tripv1.Coordinates{Latitude: 59.9, Longitude: 30.3},
				RecordedAt:  timestamppb.New(recordedAt),
			},
			wantCode: codes.OK,
		},
		{
			name: "usecase validation error",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					Execute(gomock.Any(), input).
					Return(model.TripPosition{}, fmt.Errorf("validate trip: %w", trip.ErrInvalidTrip))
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
					Execute(gomock.Any(), input).
					Return(model.TripPosition{}, fmt.Errorf("read trip: %w", trip.ErrTripNotFound))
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
					Execute(gomock.Any(), input).
					Return(model.TripPosition{}, fmt.Errorf("change trip: %w", trip.ErrTripAlreadyCompleted))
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
					Execute(gomock.Any(), input).
					Return(model.TripPosition{}, fmt.Errorf("create trip: %w", trip.ErrDriverHasActiveTrip))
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
					Execute(gomock.Any(), input).
					Return(model.TripPosition{}, errors.New("private database detail"))
				return New(useCase)
			},
			request:     request,
			wantCode:    codes.Internal,
			wantMessage: "internal server error",
		},
		{
			name: "invalid timestamp",
			setup: func(ctrl *gomock.Controller) *Handler {
				return New(NewMockuseCase(ctrl))
			},
			request: &tripv1.AddPositionRequest{
				TripId: tripID.String(), Coordinates: request.Coordinates,
				RecordedAt: &timestamppb.Timestamp{Nanos: -1},
			},
			wantCode:    codes.InvalidArgument,
			wantMessage: "invalid recorded_at: must be a valid timestamp",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			handler := tt.setup(ctrl)

			response, err := handler.AddPosition(t.Context(), tt.request)

			require.Equal(t, tt.wantCode, status.Code(err))
			require.Equal(t, tt.wantMessage, status.Convert(err).Message())
			require.True(t, proto.Equal(tt.want, response), "got %v, want %v", response, tt.want)
		})
	}
}
