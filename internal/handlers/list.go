package handlers

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skylab-kulubu/skynotify-backend/internal/database"
	"github.com/skylab-kulubu/skynotify-backend/internal/keycloak"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
	"github.com/skylab-kulubu/skynotify-backend/internal/requests"
)

type MailingListItem struct {
	ID          uuid.UUID  `json:"id"`
	Name        string     `json:"name"`
	Description *string    `json:"description"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	Source      string     `json:"source"`
	ArchivedAt  *time.Time `json:"archived_at,omitempty"`
	ArchivedBy  *string    `json:"archived_by,omitempty"`
}

type ListHandler interface {
	CreateList(c fiber.Ctx) error
	GetLists(c fiber.Ctx) error
	GetList(c fiber.Ctx) error
	UpdateList(c fiber.Ctx) error
	DeleteList(c fiber.Ctx) error
	RestoreList(c fiber.Ctx) error
	AddRecipient(c fiber.Ctx) error
	RemoveRecipient(c fiber.Ctx) error
	GetRecipients(c fiber.Ctx) error
}

type listHandlerImpl struct {
	db *database.Store
	kc keycloak.Client
}

func NewListHandler(db *database.Store, kc keycloak.Client) ListHandler {
	return &listHandlerImpl{db: db, kc: kc}
}

func dbListToItem(l database.MailingList) MailingListItem {
	return MailingListItem{
		ID: l.ID, Name: l.Name, Description: l.Description,
		CreatedAt: l.CreatedAt, UpdatedAt: l.UpdatedAt,
		Source: "internal", ArchivedAt: l.ArchivedAt, ArchivedBy: l.ArchivedBy,
	}
}

func kcGroupToItem(g *gocloak.Group) MailingListItem {
	id, _ := uuid.Parse(*g.ID)
	now := time.Now()
	path := *g.Path
	return MailingListItem{
		ID: id, Name: *g.Name, Description: &path,
		CreatedAt: now, UpdatedAt: now,
		Source: "keycloak",
	}
}

func isNotFound(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows)
}

func rejectArchivedInternalList(ctx context.Context, db *database.Store, id uuid.UUID) error {
	list, err := db.GetMailingListByIdIncludingArchived(ctx, id)
	if err == nil {
		if list.ArchivedAt != nil {
			return pgx.ErrNoRows
		}
		return nil
	}
	if isNotFound(err) {
		return nil
	}
	return err
}

// archivedInternalList finds an archived internal list: found is false for a
// current one, a Keycloak group or an unknown id, which the caller reads as
// before.
func archivedInternalList(ctx context.Context, db *database.Store, id uuid.UUID) (database.MailingList, bool, error) {
	list, err := db.GetMailingListByIdIncludingArchived(ctx, id)
	if err != nil {
		if isNotFound(err) {
			return database.MailingList{}, false, nil
		}
		return database.MailingList{}, false, err
	}
	return list, list.ArchivedAt != nil, nil
}

// userSub is a Keycloak user's subject, their id, as a send records who a
// row went to (mail_queue.recipient_sub); nil when it is not a UUID.
func userSub(u *gocloak.User) *uuid.UUID {
	sub, err := uuid.Parse(gocloak.PString(u.ID))
	if err != nil {
		return nil
	}
	return &sub
}

// groupRecipients are a Keycloak group's members a send goes to: those with
// an address, by name (their username without one), with their subject.
func groupRecipients(members []*gocloak.User) []mailer.RecipientInfo {
	recipients := make([]mailer.RecipientInfo, 0, len(members))
	for _, m := range members {
		if gocloak.PString(m.Email) == "" {
			continue
		}
		name := strings.TrimSpace(gocloak.PString(m.FirstName) + " " + gocloak.PString(m.LastName))
		if name == "" {
			name = gocloak.PString(m.Username)
		}
		recipients = append(recipients, mailer.RecipientInfo{FullName: name, Email: gocloak.PString(m.Email), Sub: userSub(m)})
	}
	return recipients
}

func userFullName(u *gocloak.User) string {
	name := strings.TrimSpace(gocloak.PString(u.FirstName) + " " + gocloak.PString(u.LastName))
	if name == "" {
		return gocloak.PString(u.Username)
	}
	return name
}

// CreateList godoc
//
//	@Summary		Liste oluştur
//	@Description	Verilen adla yeni bir e-posta listesi oluşturur.
//	@Description
//	@Description	Yetki: skynotify:lists:write rolü.
//	@Tags			Listeler
//	@Accept			json
//	@Produce		json
//	@Param			list	body		requests.CreateMailingList	true	"Liste"
//	@Success		201		{object}	database.MailingList
//	@Failure		400		{object}	apperrors.Problem	"Gövde geçersiz (validation.error)"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				createMailingList
//	@Security		keycloak
//	@Router			/mailing_lists [post]
func (h *listHandlerImpl) CreateList(c fiber.Ctx) error {
	var params requests.CreateMailingList

	if err := c.Bind().Body(&params); err != nil {
		return err
	}

	list, err := h.db.CreateMailingList(c.Context(), params.Name)
	if err != nil {
		return err
	}

	return c.Status(fiber.StatusCreated).JSON(list)
}

// GetLists godoc
//
//	@Summary		Listeleri listele
//	@Description	SkyNotify listelerini ve Keycloak gruplarını sayfa sayfa döndürür; X-Total-Count toplamı verir. q, adında ya da açıklamasında geçen listeleri ve adında ya da yolunda geçen grupları süzer; büyük-küçük harf ve Türkçe I, ı, İ, i farkı gözetilmez.
//	@Description
//	@Description	Yetki: skynotify:lists:read ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Listeler
//	@Produce		json
//	@Param			_start		query		int		false	"Başlangıç sırası"
//	@Param			_end		query		int		false	"Bitiş sırası"
//	@Param			lifecycle	query		string	false	"Durum süzgeci: current (etkin), inactive (arşivlenmiş), all"	Enums(current,inactive,all)	default(current)
//	@Param			q			query		string	false	"Ad parçası, en çok 200 karakter"
//	@Success		200			{array}		handlers.MailingListItem
//	@Failure		400			{object}	apperrors.Problem	"Parametre geçersiz"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listMailingLists
//	@Security		keycloak
//	@Router			/mailing_lists [get]
func (h *listHandlerImpl) GetLists(c fiber.Ctx) error {
	limit, offset := getPaginationParams(c)

	lifecycle, err := parseLifecycleFilter(c.Query("lifecycle"))
	if err != nil {
		return err
	}
	search, ok := searchParam(c.Query("q"))
	if !ok {
		return errSearchTooLong
	}

	var lists []database.MailingList
	var dbCount int64
	switch lifecycle {
	case lifecycleCurrent:
		lists, err = h.db.GetAllMailingLists(c.Context(), database.GetAllMailingListsParams{Limit: limit, Offset: offset, Search: search})
		if err == nil {
			dbCount, err = h.db.CountMailingLists(c.Context(), search)
		}
	case lifecycleInactive:
		lists, err = h.db.GetArchivedMailingLists(c.Context(), database.GetArchivedMailingListsParams{Limit: limit, Offset: offset, Search: search})
		if err == nil {
			dbCount, err = h.db.CountArchivedMailingLists(c.Context(), search)
		}
	case lifecycleAll:
		lists, err = h.db.GetAllMailingListsIncludingArchived(c.Context(), database.GetAllMailingListsIncludingArchivedParams{Limit: limit, Offset: offset, Search: search})
		if err == nil {
			dbCount, err = h.db.CountAllMailingListsIncludingArchived(c.Context(), search)
		}
	}
	if err != nil {
		return err
	}

	groups := []*gocloak.Group{}
	if lifecycle != lifecycleInactive {
		groups, err = h.kc.ListGroups(c.Context())
		if err != nil {
			return err
		}
		groups = groupsMatching(groups, search)
	}

	items := make([]MailingListItem, 0, len(lists)+len(groups))
	for _, l := range lists {
		items = append(items, dbListToItem(l))
	}
	for _, g := range groups {
		items = append(items, kcGroupToItem(g))
	}

	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(dbCount+int64(len(groups)), 10))
	return c.JSON(items)
}

// GetList godoc
//
//	@Summary		Listeyi getir
//	@Description	Listeyi kimliğiyle döndürür; kimlik bir SkyNotify listesi değilse Keycloak grubuna bakar. Arşivlenmiş liste yalnız lifecycle all ya da inactive ise döner; geri yüklemeden önce bakmak içindir, arşivlenmiş listeye yazılamaz.
//	@Description
//	@Description	Yetki: skynotify:lists:read ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Listeler
//	@Produce		json
//	@Param			id			path		string	true	"Liste kimliği"
//	@Param			lifecycle	query		string	false	"Listenin hangi durumda olabileceği: current (etkin), inactive (arşivlenmiş), all"	Enums(current,inactive,all)	default(current)
//	@Success		200			{object}	handlers.MailingListItem
//	@Failure		400			{object}	apperrors.Problem	"Parametre geçersiz"
//	@Failure		404			{object}	apperrors.Problem	"Liste yok"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				getMailingList
//	@Security		keycloak
//	@Router			/mailing_lists/{id} [get]
func (h *listHandlerImpl) GetList(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}
	lifecycle, err := parseLifecycleFilter(c.Query("lifecycle"))
	if err != nil {
		return err
	}
	if lifecycle != lifecycleCurrent {
		if archived, found, err := archivedInternalList(c.Context(), h.db, id); err != nil || found {
			if err != nil {
				return err
			}
			return c.JSON(dbListToItem(archived))
		}
		if lifecycle == lifecycleInactive {
			return pgx.ErrNoRows
		}
	}

	list, err := h.db.GetMailingListById(c.Context(), id)
	if err != nil {
		if !isNotFound(err) {
			return err
		}
		if err := rejectArchivedInternalList(c.Context(), h.db, id); err != nil {
			return err
		}
		group, err := h.kc.GetGroup(c.Context(), id.String())
		if err != nil {
			return err
		}
		if group == nil {
			return fiber.ErrNotFound
		}
		return c.JSON(kcGroupToItem(group))
	}

	return c.JSON(dbListToItem(list))
}

// UpdateList godoc
//
//	@Summary		Listeyi güncelle
//	@Description	Listenin adını değiştirir.
//	@Description
//	@Description	Yetki: skynotify:lists:write rolü.
//	@Tags			Listeler
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string						true	"Liste kimliği"
//	@Param			list	body		requests.UpdateMailingList	true	"Liste"
//	@Success		200		{object}	database.MailingList
//	@Failure		400		{object}	apperrors.Problem	"Gövde geçersiz (validation.error)"
//	@Failure		404		{object}	apperrors.Problem	"Liste yok"
//	@Failure		500		{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				updateMailingList
//	@Security		keycloak
//	@Router			/mailing_lists/{id} [patch]
func (h *listHandlerImpl) UpdateList(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}

	var params requests.UpdateMailingList
	if err := c.Bind().Body(&params); err != nil {
		return err
	}

	list, err := h.db.UpdateMailingList(c.Context(), database.UpdateMailingListParams{
		ID:   id,
		Name: params.Name,
	})
	if err != nil {
		return err
	}

	return c.JSON(list)
}

// DeleteList godoc
//
//	@Summary		Listeyi arşivle
//	@Description	Listeyi arşivler; alıcıları ve geçmiş gönderimleri silinmez. Tekrar istek aynı sonucu verir.
//	@Description
//	@Description	Yetki: skynotify:lists:write rolü.
//	@Tags			Listeler
//	@Produce		json
//	@Param			id	path	string	true	"Liste kimliği"
//	@Success		204	"Arşivlendi"
//	@Failure		400	{object}	apperrors.Problem	"Kimlik geçersiz"
//	@Failure		404	{object}	apperrors.Problem	"Liste yok"
//	@Failure		500	{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				deleteMailingList
//	@Security		keycloak
//	@Router			/mailing_lists/{id} [delete]
func (h *listHandlerImpl) DeleteList(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}

	if _, err := h.db.ArchiveMailingList(c.Context(), database.ArchiveMailingListParams{
		ID: id, ArchivedBy: localText(c, "user_id"),
	}); err != nil {
		return err
	}

	return c.SendStatus(fiber.StatusNoContent)
}

// RestoreList godoc
//
//	@Summary		Arşivlenmiş listeyi geri yükle
//	@Description	Arşivlenmiş SkyNotify listesini yeniden etkin yapar. Tekrar istek aynı sonucu verir.
//	@Description
//	@Description	Yetki: skynotify:lists:write rolü.
//	@Tags			Listeler
//	@Produce		json
//	@Param			id	path		string	true	"Liste kimliği"
//	@Success		200	{object}	handlers.MailingListItem
//	@Failure		404	{object}	apperrors.Problem	"Liste yok"
//	@Failure		409	{object}	apperrors.Problem	"Kayıt mevcut veriyle çakışıyor (server.conflict)"
//	@ID				restoreMailingList
//	@Security		keycloak
//	@Router			/mailing_lists/{id}/restore [post]
func (h *listHandlerImpl) RestoreList(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}

	list, err := h.db.RestoreMailingList(c.Context(), id)
	if err != nil {
		return err
	}
	return c.JSON(dbListToItem(list))
}

// AddRecipient godoc
//
//	@Summary		Listeye alıcı ekle
//	@Description	Listeye yeni bir alıcı ekler; bu adreste bir alıcı zaten varsa onu listeye bağlar.
//	@Description
//	@Description	Yetki: skynotify:lists:write rolü.
//	@Tags			Listeler
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string					true	"Liste kimliği"
//	@Param			recipient	body		requests.AddRecipient	true	"Alıcı"
//	@Success		201			{object}	database.Recipient
//	@Failure		400			{object}	apperrors.Problem	"Gövde geçersiz (validation.error)"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				addRecipient
//	@Security		keycloak
//	@Router			/mailing_lists/{id}/recipients [post]
func (h *listHandlerImpl) AddRecipient(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}

	var params requests.AddRecipient
	if err := c.Bind().Body(&params); err != nil {
		return err
	}

	recipient, err := h.db.AddRecipientToMailingList(c.Context(), database.AddRecipientToMailingListParams{
		MailListID: id,
		FullName:   params.FullName,
		Email:      params.Email,
	})
	if err != nil {
		return err
	}

	return c.Status(fiber.StatusCreated).JSON(recipient)
}

// RemoveRecipient godoc
//
//	@Summary		Alıcıyı listeden çıkar
//	@Description	Alıcıyı listeden çıkarır.
//	@Description
//	@Description	Yetki: skynotify:lists:write rolü.
//	@Tags			Listeler
//	@Produce		json
//	@Param			id			path	string	true	"Liste kimliği"
//	@Param			recipientId	path	string	true	"Alıcı kimliği"
//	@Success		204			"Çıkarıldı"
//	@Failure		400			{object}	apperrors.Problem	"Kimlik geçersiz"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				removeRecipient
//	@Security		keycloak
//	@Router			/mailing_lists/{id}/recipients/{recipientId} [delete]
func (h *listHandlerImpl) RemoveRecipient(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}

	recipientId, err := uuid.Parse(c.Params("recipientId"))
	if err != nil {
		return err
	}

	err = h.db.RemoveRecipientFromMailingListByID(c.Context(), database.RemoveRecipientFromMailingListByIDParams{
		MailListID:  id,
		RecipientID: recipientId,
	})
	if err != nil {
		return err
	}

	return c.SendStatus(fiber.StatusNoContent)
}

// GetRecipients godoc
//
//	@Summary		Listenin alıcılarını listele
//	@Description	SkyNotify listesinin ya da Keycloak grubunun alıcılarını sayfa sayfa döndürür; X-Total-Count toplamı verir.
//	@Description
//	@Description	Yetki: skynotify:lists:read ya da skynotify:mails:read rolü (yalnız okur).
//	@Tags			Listeler
//	@Produce		json
//	@Param			id			path		string	true	"Liste kimliği"
//	@Param			lifecycle	query		string	false	"Listenin hangi durumda olabileceği: current (etkin), inactive (arşivlenmiş), all; inactive ya da all arşivlenmiş listenin alıcılarını da döndürür"	Enums(current,inactive,all)	default(current)
//	@Param			_start		query		int		false	"Başlangıç sırası"
//	@Param			_end		query		int		false	"Bitiş sırası"
//	@Success		200			{array}		database.Recipient
//	@Failure		400			{object}	apperrors.Problem	"Parametre geçersiz"
//	@Failure		404			{object}	apperrors.Problem	"Ne SkyNotify listesi ne Keycloak grubu"
//	@Failure		500			{object}	apperrors.Problem	"Sunucu hatası"
//	@ID				listRecipients
//	@Security		keycloak
//	@Router			/mailing_lists/{id}/recipients [get]
func (h *listHandlerImpl) GetRecipients(c fiber.Ctx) error {
	id, err := uuid.Parse(c.Params("id"))
	if err != nil {
		return err
	}
	lifecycle, err := parseLifecycleFilter(c.Query("lifecycle"))
	if err != nil {
		return err
	}
	if lifecycle != lifecycleCurrent {
		_, found, err := archivedInternalList(c.Context(), h.db, id)
		if err != nil {
			return err
		}
		if found {
			return h.archivedRecipients(c, id)
		}
		if lifecycle == lifecycleInactive {
			return pgx.ErrNoRows
		}
	}

	_, err = h.db.GetMailingListById(c.Context(), id)
	if err != nil {
		if !isNotFound(err) {
			return err
		}
		if err := rejectArchivedInternalList(c.Context(), h.db, id); err != nil {
			return err
		}
		return h.getKeycloakGroupRecipients(c, id.String())
	}
	return h.internalRecipients(c, id)
}

// archivedRecipients serves a page of an archived internal list's
// recipients, read as they were.
func (h *listHandlerImpl) archivedRecipients(c fiber.Ctx, id uuid.UUID) error {
	limit, offset := getPaginationParams(c)
	recipients, err := h.db.GetRecipientsByMailingListIdIncludingArchived(c.Context(), database.GetRecipientsByMailingListIdIncludingArchivedParams{
		MailListID: id,
		Limit:      limit,
		Offset:     offset,
	})
	if err != nil {
		return err
	}
	count, err := h.db.CountRecipientsByMailingListIdIncludingArchived(c.Context(), id)
	if err != nil {
		return err
	}
	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(recipients)
}

// internalRecipients serves a page of a current internal list's recipients.
func (h *listHandlerImpl) internalRecipients(c fiber.Ctx, id uuid.UUID) error {
	limit, offset := getPaginationParams(c)

	recipients, err := h.db.GetRecipientsByMailingListId(c.Context(), database.GetRecipientsByMailingListIdParams{
		MailListID: id,
		Limit:      limit,
		Offset:     offset,
	})
	if err != nil {
		return err
	}

	count, err := h.db.CountRecipientsByMailingListId(c.Context(), id)
	if err != nil {
		return err
	}

	c.Response().Header.Set("X-Total-Count", strconv.FormatInt(count, 10))
	return c.JSON(recipients)
}

func (h *listHandlerImpl) getKeycloakGroupRecipients(c fiber.Ctx, groupID string) error {
	members, err := h.kc.GetGroupMembers(c.Context(), groupID)
	if errors.Is(err, keycloak.ErrGroupNotFound) {
		return fiber.ErrNotFound
	}
	if err != nil {
		return err
	}

	recipients := make([]database.Recipient, 0, len(members))
	now := time.Now()
	for _, m := range members {
		if gocloak.PString(m.Email) == "" {
			continue
		}
		uid, err := uuid.Parse(gocloak.PString(m.ID))
		if err != nil {
			continue
		}
		recipients = append(recipients, database.Recipient{
			ID:        uid,
			FullName:  userFullName(m),
			Email:     gocloak.PString(m.Email),
			CreatedAt: now,
			UpdatedAt: now,
		})
	}

	c.Response().Header.Set("X-Total-Count", strconv.Itoa(len(recipients)))
	return c.JSON(recipients)
}
