package app

import (
	"fmt"
	// "io/fs"  -- Why?
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"agenty/internal/models"
)

type App struct{}

func New() (*App, error) {
	level := slog.LevelInfo

}
