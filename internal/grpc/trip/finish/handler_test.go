package finish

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
)

func TestFinishTrip(t *testing.T) {
	id := uuid.New()
	request := &tripv1.FinishTripRequest{TripId: id.String()}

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
			useCase.EXPECT().Execute(gomock.Any(), id).Return(model.Trip{ID: id}, err)
			response, err := New(useCase).FinishTrip(t.Context(), request)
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
		_, err := New(useCase).FinishTrip(t.Context(), &tripv1.FinishTripRequest{TripId: "bad"})
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}
