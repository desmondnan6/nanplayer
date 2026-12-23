package app

import (
	"context"
	"path/filepath"

	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/jarspider"
	"github.com/arixbit/xiaomu-mobile/internal/library"
)

// JarAssets never falls back to the current working directory.
func (s *Service) JarAssets() string {
	if s.dir == "" {
		return ""
	}
	return filepath.Join(s.dir, "assets")
}

func (s *Service) JarTrusted(ref string) bool {
	return s.platform == "android" && jarspider.Trusted(ref, s.JarAssets())
}

func (s *Service) PrepareJar(ctx context.Context, ref string) (string, error) {
	if f := library.KindFailure(s.platform, config.KindCSP); f != nil {
		return "", f
	}
	return jarspider.Prepare(ctx, ref, s.JarAssets())
}

func (s *Service) TrustJar(ref, digest string) error {
	if f := library.KindFailure(s.platform, config.KindCSP); f != nil {
		return f
	}
	return jarspider.Trust(ref, digest, s.JarAssets())
}
