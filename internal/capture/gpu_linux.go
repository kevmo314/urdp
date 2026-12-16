//go:build (libav && nvgl) || vadri3

package capture

import (
	"errors"
	"os"
)

func (s *x11Source) GPUDevice() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g == nil || s.gpuFailed {
		return nil
	}
	return X11Desktop{s, int(s.g.w), int(s.g.h)}
}

func (s *x11Source) SetGPUOutput(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if enabled && (s.g == nil || s.g.gpu_pix == 0 || s.gpuFailed) {
		return errors.New("X11 GPU pixmap unavailable")
	}
	if s.gpu != enabled {
		s.refresh = true
	}
	if !enabled {
		s.vk.close()
	} else {
		s.vk.path = os.Getenv("URDP_VK_SOCKET")
	}
	s.gpu = enabled
	return nil
}
