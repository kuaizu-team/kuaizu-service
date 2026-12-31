package models

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/kuaizu-team/kuaizu-service/internal/oss"
)

const (
	MsgBizKeyCampusCooperationResult      = "MSG_CAMPUS_COOPERATION_RESULT"
	StatusNotificationCooperationApproved = "cooperation-approved"
	StatusNotificationCooperationRejected = "cooperation-rejected"
)

type CommercialOrder struct {
	OrderVersion        string          `db:"-" json:"orderVersion,omitempty"`
	OriginSchoolID      *int            `db:"origin_school_id" json:"originSchoolId"`
	OriginSchoolName    *string         `db:"origin_school_name" json:"originSchoolName"`
	PromotionStatus     string          `db:"promotion_status" json:"promotionStatus"`
	ClaimCount          int             `db:"claim_count" json:"claimCount"`
	ClaimedSchoolIDs    []int           `db:"-" json:"claimedSchoolIds"`
	Template            json.RawMessage `db:"-" json:"template"`
	TemplateJSON        *string         `db:"content_template" json:"-"`
	ID                  int64           `db:"id" json:"id"`
	Name                string          `db:"name" json:"name"`
	CompanyName         string          `db:"company_name" json:"companyName"`
	Description         *string         `db:"description" json:"description"`
	FeishuWikiNodeToken *string         `db:"feishu_wiki_node_token" json:"feishuWikiNodeToken"`
	Status              string          `db:"status" json:"status"`
	CreatedBy           *int            `db:"created_by" json:"createdBy"`
	UpdatedBy           *int            `db:"updated_by" json:"updatedBy"`
	CreatedAt           time.Time       `db:"created_at" json:"createdAt"`
	UpdatedAt           time.Time       `db:"updated_at" json:"updatedAt"`
}

// Bind approval to the exact proposal, even for multiple edits in one second.
func (o *CommercialOrder) VersionForPromotion() string {
	if o.OriginSchoolID == nil || o.PromotionStatus == "national" {
		return ""
	}
	fields, _ := json.Marshal([]any{o.ID, o.OriginSchoolID, o.PromotionStatus, o.Status,
		o.Name, o.CompanyName, o.Description, o.FeishuWikiNodeToken, o.TemplateJSON})
	return fmt.Sprintf("%x", sha256.Sum256(fields))
}

func (o *CommercialOrder) DecodeTemplate() error {
	o.OrderVersion = o.VersionForPromotion()
	if o.TemplateJSON != nil {
		if !json.Valid([]byte(*o.TemplateJSON)) {
			return fmt.Errorf("invalid commercial order template")
		}
		o.Template = json.RawMessage(*o.TemplateJSON)
	}
	return nil
}

type CooperationLink struct {
	Title  string `json:"title"`
	URL    string `json:"url"`
	Public *bool  `json:"public,omitempty"` // Missing on legacy data: inherit links_visible.
}

type CooperationContact struct {
	Type      string     `json:"type"`
	Label     string     `json:"label"`
	Value     string     `json:"value"`
	ImageURL  string     `json:"imageUrl,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Expired   bool       `json:"expired,omitempty"`
}

const CooperationQRPrefix = "campus-cooperation-qrcodes/"

func (c *CooperationContact) RefreshQRCode(now time.Time) {
	if c.Type != "wechat_group" {
		return
	}
	c.Expired = c.ExpiresAt == nil || !now.Before(*c.ExpiresAt)
	c.ImageURL = ""
	if !c.Expired && strings.HasPrefix(c.Value, CooperationQRPrefix) {
		c.ImageURL = oss.FullURL(c.Value)
	}
}

type CampusCooperation struct {
	OrderVersion         string               `db:"-" json:"orderVersion,omitempty"`
	OrderDescription     *string              `db:"order_description" json:"orderDescription"`
	OrderOriginSchoolID  *int                 `db:"order_origin_school_id" json:"orderOriginSchoolId"`
	OrderPromotionStatus string               `db:"order_promotion_status" json:"orderPromotionStatus"`
	ImageURLs            []string             `db:"-" json:"imageUrls"`
	ID                   int64                `db:"id" json:"id"`
	CommercialOrderID    int64                `db:"commercial_order_id" json:"commercialOrderId"`
	SchoolID             int                  `db:"school_id" json:"schoolId"`
	ClaimedBy            *int                 `db:"claimed_by" json:"claimedBy"`
	ClaimedAt            time.Time            `db:"claimed_at" json:"claimedAt"`
	Title                *string              `db:"title" json:"title"`
	Introduction         *string              `db:"introduction" json:"introduction"`
	TagsJSON             *string              `db:"tags" json:"-"`
	Tags                 []string             `db:"-" json:"tags"`
	ViewCount            int64                `db:"view_count" json:"viewCount"`
	LinksVisible         bool                 `db:"links_visible" json:"linksVisible"`
	LinksJSON            *string              `db:"links" json:"-"`
	ImagesVisible        bool                 `db:"images_visible" json:"imagesVisible"`
	ImageTitle           *string              `db:"image_title" json:"imageTitle"`
	ImagesJSON           *string              `db:"images" json:"-"`
	ContactsVisible      bool                 `db:"contacts_visible" json:"contactsVisible"`
	ContactsJSON         *string              `db:"contacts" json:"-"`
	ApplicationRequired  bool                 `db:"application_required" json:"applicationRequired"`
	Published            bool                 `db:"published" json:"published"`
	UpdatedBy            *int                 `db:"updated_by" json:"updatedBy"`
	UpdatedAt            time.Time            `db:"updated_at" json:"updatedAt"`
	OrderName            string               `db:"order_name" json:"orderName"`
	OrderStatus          string               `db:"order_status" json:"orderStatus"`
	OrderTemplateJSON    *string              `db:"order_template" json:"-"`
	FeishuWikiNodeToken  *string              `db:"feishu_wiki_node_token" json:"feishuWikiNodeToken"`
	OrderTemplate        json.RawMessage      `db:"-" json:"orderTemplate"`
	CompanyName          string               `db:"company_name" json:"companyName"`
	SchoolName           string               `db:"school_name" json:"schoolName"`
	Links                []CooperationLink    `db:"-" json:"links"`
	Images               []string             `db:"-" json:"images"`
	Contacts             []CooperationContact `db:"-" json:"contacts"`
}

func (c *CampusCooperation) DecodeContent() error {
	order := CommercialOrder{
		ID: c.CommercialOrderID, OriginSchoolID: c.OrderOriginSchoolID, PromotionStatus: c.OrderPromotionStatus,
		Status: c.OrderStatus, Name: c.OrderName, CompanyName: c.CompanyName, Description: c.OrderDescription,
		FeishuWikiNodeToken: c.FeishuWikiNodeToken, TemplateJSON: c.OrderTemplateJSON,
	}
	c.OrderVersion = order.VersionForPromotion()
	if c.OrderTemplateJSON != nil {
		if !json.Valid([]byte(*c.OrderTemplateJSON)) {
			return fmt.Errorf("invalid commercial order template")
		}
		c.OrderTemplate = json.RawMessage(*c.OrderTemplateJSON)
	}
	c.Tags = []string{}
	c.Links = []CooperationLink{}
	c.Images = []string{}
	c.Contacts = []CooperationContact{}
	for _, field := range []struct {
		raw    *string
		target interface{}
	}{
		{c.TagsJSON, &c.Tags}, {c.LinksJSON, &c.Links}, {c.ImagesJSON, &c.Images}, {c.ContactsJSON, &c.Contacts},
	} {
		if field.raw != nil {
			if err := json.Unmarshal([]byte(*field.raw), field.target); err != nil {
				return err
			}
		}
	}
	if c.Tags == nil {
		c.Tags = []string{}
	}
	if c.Links == nil {
		c.Links = []CooperationLink{}
	}
	if c.Images == nil {
		c.Images = []string{}
	}
	if c.Contacts == nil {
		c.Contacts = []CooperationContact{}
	}
	for i := range c.Contacts {
		c.Contacts[i].RefreshQRCode(time.Now())
	}
	c.ImageURLs = make([]string, 0, len(c.Images))
	for _, key := range c.Images {
		c.ImageURLs = append(c.ImageURLs, oss.FullURL(key))
	}
	return nil
}

type CooperationApplication struct {
	ID               int64           `db:"id" json:"id"`
	CooperationID    int64           `db:"cooperation_id" json:"cooperationId"`
	UserID           int             `db:"user_id" json:"userId"`
	AttemptNo        int             `db:"attempt_no" json:"attemptNo"`
	Status           string          `db:"status" json:"status"`
	ProfileJSON      *string         `db:"profile_snapshot" json:"-"`
	ProfileSnapshot  json.RawMessage `db:"-" json:"profileSnapshot,omitempty"`
	AppliedAt        time.Time       `db:"applied_at" json:"appliedAt"`
	ReviewedBy       *int            `db:"reviewed_by" json:"reviewedBy"`
	ReviewedAt       *time.Time      `db:"reviewed_at" json:"reviewedAt"`
	ReviewRemark     *string         `db:"review_remark" json:"reviewRemark,omitempty"`
	CooperationTitle *string         `db:"cooperation_title" json:"cooperationTitle"`
	CompanyName      string          `db:"company_name" json:"companyName"`
	SchoolName       string          `db:"school_name" json:"schoolName"`
}
