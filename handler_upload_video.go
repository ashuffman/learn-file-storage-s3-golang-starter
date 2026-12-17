package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/bootdotdev/learn-file-storage-s3-golang-starter/internal/auth"
	"github.com/google/uuid"
)

func (cfg *apiConfig) handlerUploadVideo(w http.ResponseWriter, r *http.Request) {
	const maxMemory = 1 << 30

	videoIDString := r.PathValue("videoID")
	videoID, err := uuid.Parse(videoIDString)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid ID", err)
		return
	}

	token, err := auth.GetBearerToken(r.Header)
	if err != nil {
		respondWithError(w, http.StatusUnauthorized, "Couldn't find JWT", err)
		return
	}

	userID, err := auth.ValidateJWT(token, cfg.jwtSecret)
	if err != nil {
		respondWithError(w, http.StatusUnauthorized, "Couldn't validate JWT", err)
		return
	}

	video, err := cfg.db.GetVideo(videoID)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "Couldn't retrieve video", err)
		return
	} else if video.CreateVideoParams.UserID != userID {
		respondWithError(w, http.StatusForbidden, "Not authorized to upload to specfied account", errors.New("user does not own this video"))
		return
	}

	srcFile, srcFileHeader, err := r.FormFile("video")
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Couldn't retrieve file", err)
		return
	}
	defer srcFile.Close()

	mediaType, _, err := mime.ParseMediaType(srcFileHeader.Header.Get("Content-Type"))
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Couldn't parse media type", err)
		return
	} else if mediaType != "video/mp4" {
		respondWithError(w, http.StatusBadRequest, "Videos must be in mp4 format", err)
		return
	}

	tempFile, err := os.CreateTemp("", "tubely-upload.mp4")
	defer os.Remove(tempFile.Name())
	defer tempFile.Close()

	_, err = io.Copy(tempFile, srcFile)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "Failed to copy file", err)
		return
	}

	ratio, err := getVideoAspectRatio(tempFile.Name())

	tempFile.Seek(0, io.SeekStart)

	faststartFilePath, err := processVideoForFastStart(tempFile.Name())
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "Failed to process file for faststart", err)
		return
	}

	faststartFile, err := os.Open(faststartFilePath)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "Failed to open file", err)
	}
	defer os.Remove(faststartFile.Name())
	defer faststartFile.Close()

	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		respondWithError(w, http.StatusInternalServerError, "Failed to save file", err)
		return
	}
	fileID := base64.RawURLEncoding.EncodeToString(b)
	fileExtension := strings.Split(mediaType, "/")[1]
	fileKey := fmt.Sprintf("%v/%v.%v", ratio, fileID, fileExtension)

	params := s3.PutObjectInput{
		Bucket:      &cfg.s3Bucket,
		Key:         &fileKey,
		Body:        faststartFile,
		ContentType: &mediaType,
	}

	cfg.s3Client.PutObject(r.Context(), &params)

	videoURL := fmt.Sprintf("https://%v.s3.%v.amazonaws.com/%v", cfg.s3Bucket, cfg.s3Region, fileKey)
	video.VideoURL = &videoURL
	cfg.db.UpdateVideo(video)

}

func getVideoAspectRatio(filePath string) (string, error) {
	type metatdata struct {
		Streams []struct {
			Width  int `json:"width"`
			Height int `json:"height"`
		}
	}

	cmd := exec.Command("ffprobe", "-v", "error", "-print_format", "json", "-show_streams", filePath)
	buffer := bytes.Buffer{}
	cmd.Stdout = &buffer
	err := cmd.Run()
	if err != nil {
		return "", err
	}

	dimensions := metatdata{}
	if err := json.Unmarshal(buffer.Bytes(), &dimensions); err != nil {
		return "", err
	}

	switch aspectRatio(dimensions.Streams[0].Width, dimensions.Streams[0].Height) {
	case "16:9":
		return "landscape", nil
	case "9:16":
		return "portrait", nil
	default:
		return "other", nil
	}
}

func aspectRatio(width, height int) string {
	if width > height {
		divisor := width / 16
		if height/divisor == 9 {
			return "16:9"
		} else {
			return "other"
		}
	} else if height > width {
		divisor := height / 16
		if width/divisor == 9 {
			return "9:16"
		} else {
			return "other"
		}
	} else {
		return "other"
	}
}

func processVideoForFastStart(filePath string) (string, error) {
	output := filePath + ".processing"

	cmd := exec.Command("ffmpeg", "-i", filePath, "-c", "copy", "-movflags", "faststart", "-f", "mp4", output)

	err := cmd.Run()
	if err != nil {
		return "", err
	}

	return output, nil
}
