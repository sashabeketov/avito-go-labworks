package create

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
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/trip/create"
)

func TestCreateTrip(t *testing.T) {
	tripID := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	userID := uuid.MustParse("00000000-0000-4000-8000-000000000002")
	driverID := uuid.MustParse("00000000-0000-4000-8000-000000000003")
	startedAt := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	price := int64(1450)
	request := &tripv1.CreateTripRequest{
		UserId: userID.String(), DriverId: driverID.String(), Price: &price,
		StartPoint: &tripv1.Coordinates{Latitude: 59.9, Longitude: 30.3},
		EndPoint:   &tripv1.Coordinates{Latitude: 59.92, Longitude: 30.36},
	}
	input := createuc.Input{
		UserID: userID, DriverID: driverID, Price: price,
		StartPoint: vobject.Coordinates{Latitude: 59.9, Longitude: 30.3},
		EndPoint:   vobject.Coordinates{Latitude: 59.92, Longitude: 30.36},
	}
	created := model.Trip{
		ID: tripID, UserID: userID, DriverID: driverID,
		StartPoint: input.StartPoint, EndPoint: input.EndPoint,
		Price: vobject.Money(price), Status: vobject.TripStatusActive, StartedAt: startedAt,
	}

	tests := []struct {
		name        string
		setup       func(ctrl *gomock.Controller) *Handler
		request     *tripv1.CreateTripRequest
		want        *tripv1.Trip
		wantCode    codes.Code
		wantMessage string
	}{
		{
			name: "trip created",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					Execute(gomock.Any(), input).
					Return(created, nil)
				return New(useCase)
			},
			request: request,
			want: &tripv1.Trip{
				Id: tripID.String(), UserId: userID.String(), DriverId: driverID.String(),
				StartPoint: &tripv1.Coordinates{Latitude: 59.9, Longitude: 30.3},
				EndPoint:   &tripv1.Coordinates{Latitude: 59.92, Longitude: 30.36},
				Price:      price, Status: tripv1.TripStatus_TRIP_STATUS_ACTIVE,
				StartedAt: timestamppb.New(startedAt),
			},
			wantCode: codes.OK,
		},
		{
			name: "usecase validation error",
			setup: func(ctrl *gomock.Controller) *Handler {
				useCase := NewMockuseCase(ctrl)
				useCase.EXPECT().
					Execute(gomock.Any(), input).
					Return(model.Trip{}, fmt.Errorf("validate trip: %w", trip.ErrInvalidTrip))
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
					Return(model.Trip{}, fmt.Errorf("read trip: %w", trip.ErrTripNotFound))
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
					Return(model.Trip{}, fmt.Errorf("change trip: %w", trip.ErrTripAlreadyCompleted))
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
					Return(model.Trip{}, fmt.Errorf("create trip: %w", trip.ErrDriverHasActiveTrip))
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
					Return(model.Trip{}, errors.New("private database detail"))
				return New(useCase)
			},
			request:     request,
			wantCode:    codes.Internal,
			wantMessage: "internal server error",
		},
		{
			name: "missing price",
			setup: func(ctrl *gomock.Controller) *Handler {
				return New(NewMockuseCase(ctrl))
			},
			request: &tripv1.CreateTripRequest{
				UserId: userID.String(), DriverId: driverID.String(),
				StartPoint: request.StartPoint, EndPoint: request.EndPoint,
			},
			wantCode:    codes.InvalidArgument,
			wantMessage: "invalid price: must be provided",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			handler := tt.setup(ctrl)

			response, err := handler.CreateTrip(t.Context(), tt.request)

			require.Equal(t, tt.wantCode, status.Code(err))
			require.Equal(t, tt.wantMessage, status.Convert(err).Message())
			require.True(t, proto.Equal(tt.want, response), "got %v, want %v", response, tt.want)
		})
	}
}
