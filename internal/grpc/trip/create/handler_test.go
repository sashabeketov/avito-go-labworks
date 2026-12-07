package create

import (
	"errors"
	"fmt"
	"testing"
	"uuid"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sashabeketov/avito-go-labworks/internal/domain/trip"
	tripv1 "github.com/sashabeketov/avito-go-labworks/internal/generated/trip/v1"
	"github.com/sashabeketov/avito-go-labworks/internal/model"
	createuc "github.com/sashabeketov/avito-go-labworks/internal/usecase/trip/create"
)

func TestCreateTrip(t *testing.T) {
	id := uuid.New()
	var price int64
	request := &tripv1.CreateTripRequest{
		UserId: id.String(), DriverId: id.String(),
		StartPoint: &tripv1.Coordinates{}, EndPoint: &tripv1.Coordinates{}, Price: &price,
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
			useCase.EXPECT().Execute(gomock.Any(), createuc.Input{UserID: id, DriverID: id}).Return(model.Trip{ID: id}, err)
			response, err := New(useCase).CreateTrip(t.Context(), request)
			require.Equal(t, test.code, status.Code(err))
			if test.code == codes.OK {
				require.Equal(t, id.String(), response.GetId())
			} else {
				require.Nil(t, response)
				require.NotContains(t, status.Convert(err).Message(), "private database detail")
			}
		})
	}

	t.Run("invalid protobuf input", func(t *testing.T) {
		useCase := NewMockuseCase(gomock.NewController(t))
		_, err := New(useCase).CreateTrip(t.Context(), &tripv1.CreateTripRequest{
			UserId: id.String(), DriverId: id.String(),
			StartPoint: &tripv1.Coordinates{}, EndPoint: &tripv1.Coordinates{},
		})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}
