package appui

import (
	"errors"
	"testing"
)

type fillingSettingsOpenerStub struct {
	err   error
	opens int
}

func (s *fillingSettingsOpenerStub) Open() error {
	s.opens++
	return s.err
}

func TestOpenAndroidFillingSettingsAction(t *testing.T) {
	heistErr := errors.New("casino settings door jammed")
	tests := []struct {
		name      string
		opener    fillingSettingsOpener
		wantOpens int
		wantErr   bool
		wantCause error
	}{
		{name: "Rusty opens setup", opener: &fillingSettingsOpenerStub{}, wantOpens: 1},
		{name: "Linus reports Android failure", opener: &fillingSettingsOpenerStub{err: heistErr}, wantOpens: 1, wantErr: true, wantCause: heistErr},
		{name: "Danny has no Android bridge", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u := &ui{fillingSettings: tt.opener}
			err := u.openAndroidFillingSettingsAction()
			if gotErr := err != nil; gotErr != tt.wantErr {
				t.Errorf("openAndroidFillingSettingsAction() error = %v, want error presence = %t", err, tt.wantErr)
			}
			if tt.wantCause != nil && !errors.Is(err, tt.wantCause) {
				t.Errorf("openAndroidFillingSettingsAction() error = %v, want cause %v", err, tt.wantCause)
			}
			if tt.opener == nil {
				return
			}
			if got := tt.opener.(*fillingSettingsOpenerStub).opens; got != tt.wantOpens {
				t.Errorf("openAndroidFillingSettingsAction() opens = %d, want %d", got, tt.wantOpens)
			}
		})
	}
}
