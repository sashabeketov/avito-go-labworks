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
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/position/create"
)

func TestAddPosition(t *testing.T) {
	id := uuid.New()
	recordedAt := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	request := &tripv1.AddPositionRequest{
		TripId: id.String(), Coordinates: &tripv1.Coordinates{},
		RecordedAt: timestamppb.New(recordedAt),
	}

	for _, test := range []struct {
		name string
		err  error
		code codes.Code
	}{
		{name: "success", code: codes.OK},
		{name: "validation", err: trip.ErrInvalidTrip, code: codes.InvalidArgument},
		{name: "missing", err: trip.ErrTripNotFound, code: codes.NotFound},
		{name: "completed", err: trip.ErrTripAlreadyCompleted, code: codes.FailedPrecondition},
		{name: "busy driver", err: trip.ErrDriverHasActiveTrip, code: codes.AlreadyExists},
		{name: "unexpected", err: errors.New("private database detail"), code: codes.Internal},
	} {
		t.Run(test.name, func(t *testing.T) {
			useCase := NewMockuseCase(gomock.NewController(t))
			var err error
			if test.err != nil {
				err = fmt.Errorf("usecase context: %w", test.err)
			}
			useCase.EXPECT().Execute(gomock.Any(), createuc.Input{TripID: id, RecordedAt: recordedAt}).Return(model.TripPosition{TripID: id, RecordedAt: recordedAt}, err)
			response, err := New(useCase).AddPosition(t.Context(), request)
			require.Equal(t, test.code, status.Code(err))
			if test.code == codes.OK {
				require.Equal(t, id.String(), response.GetTripId())
			} else {
				require.Nil(t, response)
				require.NotContains(t, status.Convert(err).Message(), "private database detail")
			}
		})
	}

	t.Run("invalid protobuf input", func(t *testing.T) {
		useCase := NewMockuseCase(gomock.NewController(t))
		_, err := New(useCase).AddPosition(t.Context(), &tripv1.AddPositionRequest{
			TripId: id.String(), Coordinates: &tripv1.Coordinates{},
			RecordedAt: &timestamppb.Timestamp{Nanos: -1},
		})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}
