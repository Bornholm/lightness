package gorm

import (
	"context"

	"gorm.io/gorm"

	"github.com/bornholm/lightness/internal/core/model"
	"github.com/bornholm/lightness/internal/core/port"
)

var _ port.MCPStore = &Store{}

func (s *Store) ListMCPServers(ctx context.Context) ([]model.MCPServer, error) {
	var servers []model.MCPServer
	if err := s.db.WithContext(ctx).Order("id").Find(&servers).Error; err != nil {
		return nil, translate(err)
	}

	return servers, nil
}

func (s *Store) GetMCPServer(ctx context.Context, id string) (*model.MCPServer, error) {
	var server model.MCPServer
	if err := s.db.WithContext(ctx).First(&server, "id = ?", id).Error; err != nil {
		return nil, translate(err)
	}

	return &server, nil
}

func (s *Store) CreateMCPServer(ctx context.Context, server *model.MCPServer) error {
	return translate(s.db.WithContext(ctx).Create(server).Error)
}

func (s *Store) SaveMCPServer(ctx context.Context, server *model.MCPServer) error {
	return translate(s.db.WithContext(ctx).Save(server).Error)
}

func (s *Store) DeleteMCPServer(ctx context.Context, id string) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&model.MCPTool{}, "server_id = ?", id).Error; err != nil {
			return err
		}

		if err := tx.Delete(&model.MCPCredential{}, "server_id = ?", id).Error; err != nil {
			return err
		}

		return tx.Delete(&model.MCPServer{}, "id = ?", id).Error
	})

	return translate(err)
}

func (s *Store) ListMCPTools(ctx context.Context, serverID string) ([]model.MCPTool, error) {
	query := s.db.WithContext(ctx).Order("server_id, name")
	if serverID != "" {
		query = query.Where("server_id = ?", serverID)
	}

	var tools []model.MCPTool
	if err := query.Find(&tools).Error; err != nil {
		return nil, translate(err)
	}

	return tools, nil
}

func (s *Store) GetMCPTool(ctx context.Context, serverID, name string) (*model.MCPTool, error) {
	var tool model.MCPTool
	if err := s.db.WithContext(ctx).First(&tool, "server_id = ? AND name = ?", serverID, name).Error; err != nil {
		return nil, translate(err)
	}

	return &tool, nil
}

func (s *Store) SaveMCPTool(ctx context.Context, tool *model.MCPTool) error {
	return translate(s.db.WithContext(ctx).Save(tool).Error)
}

func (s *Store) GetMCPCredential(ctx context.Context, userID, serverID string) (*model.MCPCredential, error) {
	var credential model.MCPCredential
	if err := s.db.WithContext(ctx).First(&credential, "user_id = ? AND server_id = ?", userID, serverID).Error; err != nil {
		return nil, translate(err)
	}

	return &credential, nil
}

func (s *Store) ListMCPCredentials(ctx context.Context, userID string) ([]model.MCPCredential, error) {
	var credentials []model.MCPCredential
	if err := s.db.WithContext(ctx).Where("user_id = ?", userID).Order("server_id").Find(&credentials).Error; err != nil {
		return nil, translate(err)
	}

	return credentials, nil
}

// ListServerCredentials returns what every user holds for a server.
func (s *Store) ListServerCredentials(ctx context.Context, serverID string) ([]model.MCPCredential, error) {
	var credentials []model.MCPCredential
	err := s.db.WithContext(ctx).Where("server_id = ?", serverID).Order("user_id").Find(&credentials).Error

	return credentials, translate(err)
}

func (s *Store) SaveMCPCredential(ctx context.Context, credential *model.MCPCredential) error {
	return translate(s.db.WithContext(ctx).Save(credential).Error)
}

func (s *Store) DeleteMCPCredential(ctx context.Context, userID, serverID string) error {
	query := s.db.WithContext(ctx).Where("server_id = ?", serverID)
	if userID != "" {
		query = query.Where("user_id = ?", userID)
	}

	return translate(query.Delete(&model.MCPCredential{}).Error)
}
