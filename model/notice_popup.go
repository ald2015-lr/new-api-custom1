package model

import (
	"errors"
	"slices"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// noticeImageDeleteBatch keeps each IN list under SQLite's bound-variable
// limit.
const noticeImageDeleteBatch = 500

// NoticeImage is an image uploaded for the System Notice (and its popup),
// addressed by the SHA-256 of its bytes. Rows never change; a new image is a
// new row. Data is standard base64 (no data: prefix) in LongText, the column
// type TaskPlugin.Icon uses: a 2 MiB image is 2.67 MiB of base64, beyond the
// 64 KiB of a bare MySQL TEXT and under MySQL 5.7's default 4 MiB
// max_allowed_packet.
type NoticeImage struct {
	Hash      string   `json:"hash" gorm:"primaryKey;size:64"`    // lowercase hex sha256 of the bytes
	MimeType  string   `json:"mime_type" gorm:"size:32;not null"` // image/png | image/jpeg | image/gif | image/webp
	Size      int      `json:"size" gorm:"not null"`              // decoded bytes
	Data      LongText `json:"-" gorm:"not null"`
	CreatedAt int64    `json:"created_at" gorm:"not null;index"` // unix seconds; refreshed on re-upload
}

// NoticePopupAck is the last notice popup revision a signed-in user closed.
// One row per user. Revisions are compared for equality, never ordered.
type NoticePopupAck struct {
	UserId         int   `json:"user_id" gorm:"primaryKey;autoIncrement:false"`
	Revision       int64 `json:"revision" gorm:"not null"`
	AcknowledgedAt int64 `json:"acknowledged_at" gorm:"not null"`
}

// SaveNoticeImage stores an uploaded image. Uploading the same bytes again
// keeps the one row and refreshes created_at, so the retention period starts
// over.
func SaveNoticeImage(image *NoticeImage) error {
	return DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "hash"}},
		DoUpdates: clause.AssignmentColumns([]string{"created_at"}),
	}).Create(image).Error
}

// FindNoticeImage reads one image by its hash; gorm.ErrRecordNotFound when
// there is none.
func FindNoticeImage(hash string) (*NoticeImage, error) {
	var image NoticeImage
	if err := DB.Where(&NoticeImage{Hash: hash}).Take(&image).Error; err != nil {
		return nil, err
	}
	return &image, nil
}

// DeleteUnreferencedNoticeImages deletes the images created before
// createdBefore whose hash does not appear in referenced, and returns how
// many it deleted. The delete repeats the age condition: uploads are not
// serialized with this cleanup, and an image uploaded again after the hashes
// were read has a fresh created_at and must survive.
func DeleteUnreferencedNoticeImages(referenced string, createdBefore int64) (int64, error) {
	var hashes []string
	if err := DB.Model(&NoticeImage{}).Where("created_at < ?", createdBefore).Pluck("hash", &hashes).Error; err != nil {
		return 0, err
	}
	unreferenced := slices.DeleteFunc(hashes, func(hash string) bool {
		return strings.Contains(referenced, hash)
	})
	var deleted int64
	for batch := range slices.Chunk(unreferenced, noticeImageDeleteBatch) {
		result := DB.Where("hash IN ? AND created_at < ?", batch, createdBefore).Delete(&NoticeImage{})
		if result.Error != nil {
			return deleted, result.Error
		}
		deleted += result.RowsAffected
	}
	return deleted, nil
}

// GetNoticePopupSeenRevision is the notice popup revision the user last
// closed; 0 when they never closed one.
func GetNoticePopupSeenRevision(userId int) (int64, error) {
	var ack NoticePopupAck
	err := DB.Take(&ack, "user_id = ?", userId).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return ack.Revision, nil
}

// RecordNoticePopupAck records that the user closed the popup of revision.
// Recording the revision the row already holds writes nothing.
func RecordNoticePopupAck(userId int, revision int64, acknowledgedAt int64) error {
	var current NoticePopupAck
	err := DB.Take(&current, "user_id = ?", userId).Error
	if err == nil && current.Revision == revision {
		return nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	return DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"revision", "acknowledged_at"}),
	}).Create(&NoticePopupAck{UserId: userId, Revision: revision, AcknowledgedAt: acknowledgedAt}).Error
}
