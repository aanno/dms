package dms

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/anacrolix/ffprobe"

	"github.com/anacrolix/dms/dlna"
	"github.com/anacrolix/dms/misc"
	"github.com/anacrolix/dms/upnp"
	"github.com/anacrolix/dms/upnpav"
)

const dmsMetadataSuffix = ".dms.json"

type contentDirectoryService struct {
	*Server
	upnp.Eventing
}

func (cds *contentDirectoryService) updateIDString() string {
	return fmt.Sprintf("%d", uint32(os.Getpid()))
}

type dmsDynamicStreamResource struct {
	// (optional) DLNA profile name to include in the response e.g. MPEG_PS_PAL
	DlnaProfileName string
	// (optional) DLNA.ORG_FLAGS if you need to override the default (8D500000000000000000000000000000)
	DlnaFlags string
	// required: mime type, e.g. video/mpeg
	MimeType string
	// (optional) resolution, e.g. 640x360
	Resolution string
	// (optional) bitrate, e.g. 721
	Bitrate uint
	// required: OS command to generate this resource on the fly
	Command string
}

type dmsDynamicMediaItem struct {
	// (optional) Title of this media item. Defaults to the filename, if omitted
	Title string
	// (optional) Type of media. Allowed values: "audio", "video". Defaults to video if omitted
	Type string
	// (optional) duration, e.g. 0:21:37.922
	Duration string
	// required: an array of available versions
	Resources []dmsDynamicStreamResource
}

func readDynamicStream(fsys fs.FS, metadataPath string) (*dmsDynamicMediaItem, error) {
	bytes, err := fs.ReadFile(fsys, metadataPath)
	if err != nil {
		return nil, err
	}
	var re dmsDynamicMediaItem
	err = json.Unmarshal(bytes, &re)
	if err != nil {
		return nil, err
	}
	return &re, nil
}

func (me *contentDirectoryService) cdsObjectDynamicStreamToUpnpavObject(cdsObject object, fileInfo fs.FileInfo, host, userAgent string) (ret interface{}, err error) {
	// at this point we know that entryFilePath points to a .dms.json file; slurp and parse
	dmsMediaItem, err := readDynamicStream(me.FS, cdsObject.FilePath())
	if err != nil {
		me.Logger.Info("file ignored", "path", cdsObject.FilePath(), "error", err)
		return
	}

	obj := upnpav.Object{
		ID:         cdsObject.ID(),
		Restricted: 1,
		ParentID:   cdsObject.ParentID(),
	}
	iconURI := (&url.URL{
		Scheme: "http",
		Host:   host,
		Path:   iconPath,
		RawQuery: url.Values{
			"path": {cdsObject.Path},
		}.Encode(),
	}).String()
	obj.Icon = iconURI
	// TODO(anacrolix): This might not be necessary due to item res image
	// element.
	obj.AlbumArtURI = iconURI

	switch dmsMediaItem.Type {
	case "video":
		obj.Class = "object.item.videoItem"
	case "audio":
		obj.Class = "object.item.audioItem"
	default:
		obj.Class = "object.item.videoItem"
	}

	obj.Title = dmsMediaItem.Title
	if obj.Title == "" {
		obj.Title = strings.TrimSuffix(fileInfo.Name(), dmsMetadataSuffix)
	}
	obj.Date = upnpav.Timestamp{Time: fileInfo.ModTime()}

	item := upnpav.Item{
		Object: obj,
		// Capacity: 1 for icon, plus resources.
		Res: make([]upnpav.Resource, 0, 1+len(dmsMediaItem.Resources)),
	}
	for i, dmsStream := range dmsMediaItem.Resources {
		// default flags borrowed from Serviio: DLNA_ORG_FLAG_SENDER_PACED | DLNA_ORG_FLAG_S0_INCREASE | DLNA_ORG_FLAG_SN_INCREASE | DLNA_ORG_FLAG_STREAMING_TRANSFER_MODE | DLNA_ORG_FLAG_BACKGROUND_TRANSFERT_MODE | DLNA_ORG_FLAG_DLNA_V15
		flags := "8D500000000000000000000000000000"
		if dmsStream.DlnaFlags != "" {
			flags = dmsStream.DlnaFlags
		}
		item.Res = append(item.Res, upnpav.Resource{
			URL: (&url.URL{
				Scheme: "http",
				Host:   host,
				Path:   resPath,
				RawQuery: url.Values{
					"path":  {cdsObject.Path},
					"index": {strconv.Itoa(i)},
				}.Encode(),
			}).String(),
			ProtocolInfo: fmt.Sprintf("http-get:*:%s:%s", dmsStream.MimeType, dlna.ContentFeatures{
				ProfileName:     dmsStream.DlnaProfileName,
				SupportRange:    false,
				SupportTimeSeek: false,
				Transcoded:      true,
				Flags:           flags,
			}.String()),
			Bitrate:    dmsStream.Bitrate,
			Duration:   dmsMediaItem.Duration,
			Resolution: dmsStream.Resolution,
		})
	}

	// and an icon
	item.Res = append(item.Res, upnpav.Resource{
		URL: (&url.URL{
			Scheme: "http",
			Host:   host,
			Path:   iconPath,
			RawQuery: url.Values{
				"path": {cdsObject.Path},
				"c":    {"jpeg"},
			}.Encode(),
		}).String(),
		ProtocolInfo: "http-get:*:image/jpeg:DLNA.ORG_PN=JPEG_TN",
	})

	ret = item
	return
}

// Turns the given entry and DMS host into a UPnP object. A nil object is
// returned if the entry is not of interest.
func (me *contentDirectoryService) cdsObjectToUpnpavObject(
	cdsObject object,
	fileInfo fs.FileInfo,
	host, userAgent string,
) (ret interface{}, err error) {
	entryFilePath := cdsObject.FilePath()
	ignored, err := me.IgnorePath(entryFilePath)
	if err != nil {
		return
	}
	if ignored {
		return
	}
	isDmsMetadata := strings.HasSuffix(entryFilePath, dmsMetadataSuffix)
	if !fileInfo.IsDir() && me.AllowDynamicStreams && isDmsMetadata {
		return me.cdsObjectDynamicStreamToUpnpavObject(cdsObject, fileInfo, host, userAgent)
	}

	if fileInfo.IsDir() {
		if childCount := me.objectChildCount(cdsObject); childCount != 0 {
			ret = folderObject(cdsObject, fileInfo, childCount)
		}
		return
	}
	obj := upnpav.Object{
		ID:         cdsObject.ID(),
		Restricted: 1,
		ParentID:   cdsObject.ParentID(),
	}
	if !fileInfo.Mode().IsRegular() {
		me.Logger.Info("ignored: non-regular file", "path", cdsObject.FilePath())
		return
	}
	mimeType, err := MimeTypeByPath(me.FS, entryFilePath)
	if err != nil {
		return
	}
	if !mimeType.IsMedia() {
		if isDmsMetadata {
			me.Logger.Debug(
				"ignored: enable support for dynamic streams via the -allowDynamicStreams command line flag",
				"path", cdsObject.FilePath())
		} else {
			me.Logger.Debug("ignored: non-media file", "path", cdsObject.FilePath(), "mime_type", mimeType)
		}
		return
	}
	iconURI := (&url.URL{
		Scheme: "http",
		Host:   host,
		Path:   iconPath,
		RawQuery: url.Values{
			"path": {cdsObject.Path},
		}.Encode(),
	}).String()
	obj.Icon = iconURI
	// TODO(anacrolix): This might not be necessary due to item res image
	// element.
	obj.AlbumArtURI = iconURI
	obj.Class = "object.item." + mimeType.Type() + "Item"
	var (
		ffInfo        *ffprobe.Info
		nativeBitrate uint
		resDuration   string
	)
	if !me.NoProbe {
		var probeErr error
		ffInfo, probeErr = me.ffmpegProbe(entryFilePath)
		switch probeErr {
		case nil:
			if ffInfo != nil {
				nativeBitrate, _ = ffInfo.Bitrate()
				if d, err := ffInfo.Duration(); err == nil {
					resDuration = misc.FormatDurationSexagesimal(d)
				}
			}
		case ffprobe.ExeNotFound:
		default:
			me.Logger.Info("error probing", "path", entryFilePath, "error", probeErr)
		}
	}
	if obj.Title == "" {
		obj.Title = fileInfo.Name()
	}
	resolution := func() string {
		if ffInfo != nil {
			for _, strm := range ffInfo.Streams {
				if strm["codec_type"] != "video" {
					continue
				}
				width, wok := strm["width"].(float64)
				height, hok := strm["height"].(float64)
				if !wok || !hok {
					return ""
				}
				return fmt.Sprintf("%.0fx%.0f", width, height)
			}
		}
		return ""
	}()
	item := upnpav.Item{
		Object: obj,
		// Capacity: 1 for raw, 1 for icon, plus transcodes.
		Res: make([]upnpav.Resource, 0, 2+len(transcodes)),
	}
	item.Res = append(item.Res, upnpav.Resource{
		URL: (&url.URL{
			Scheme: "http",
			Host:   host,
			Path:   resPath,
			RawQuery: url.Values{
				"path": {cdsObject.Path},
			}.Encode(),
		}).String(),
		ProtocolInfo: fmt.Sprintf("http-get:*:%s:%s", mimeType, dlna.ContentFeatures{
			SupportRange: true,
		}.String()),
		Bitrate:    nativeBitrate,
		Duration:   resDuration,
		Size:       uint64(fileInfo.Size()),
		Resolution: resolution,
	})
	if mimeType.IsVideo() {
		if !me.NoTranscode {
			item.Res = append(item.Res, transcodeResources(host, cdsObject.Path, resolution, resDuration)...)
		}
		item.Res = append(item.Res, upnpav.Resource{
			URL: (&url.URL{
				Scheme: "http",
				Host:   host,
				Path:   subtitlePath,
				RawQuery: url.Values{
					"path": {cdsObject.Path},
				}.Encode(),
			}).String(),
			ProtocolInfo: "http-get:*:text/srt:*",
		})
	}
	if mimeType.IsVideo() || mimeType.IsImage() {
		item.Res = append(item.Res, upnpav.Resource{
			URL: (&url.URL{
				Scheme: "http",
				Host:   host,
				Path:   iconPath,
				RawQuery: url.Values{
					"path": {cdsObject.Path},
					"c":    {"jpeg"},
				}.Encode(),
			}).String(),
			ProtocolInfo: "http-get:*:image/jpeg:DLNA.ORG_PN=JPEG_TN",
		})
	}
	ret = item
	return
}

// folderObject is the UPnP object of a folder with childCount entries of interest.
func folderObject(cdsObject object, fileInfo fs.FileInfo, childCount int) upnpav.Container {
	return upnpav.Container{
		Object: upnpav.Object{
			ID:         cdsObject.ID(),
			Restricted: 1,
			ParentID:   cdsObject.ParentID(),
			Class:      "object.container.storageFolder",
			Title:      fileInfo.Name(),
		},
		ChildCount: childCount,
	}
}

// containerListing is what readContainer needs from the file system: the
// folder's files of interest, and its subfolders that have entries of interest,
// with their child counts. Cached (browseCache). Judging the files here, without
// making their objects, gives the number of entries before the page is chosen:
// only the page's files are probed.
func (me *contentDirectoryService) containerListing(o object) ([]browseListingEntry, error) {
	value, err := me.browseCache.get(browseCacheKey{browseCacheListing, o.Path}, func() (any, error) {
		fileInfos, err := o.readDir(me.FS)
		if err != nil {
			return nil, err
		}
		entries := make([]browseListingEntry, 0, len(fileInfos))
		for _, fi := range fileInfos {
			child := object{path.Join(o.Path, fi.Name()), me.RootObjectPath}
			if !fi.IsDir() {
				ofInterest, err := me.isOfInterest(child, fi)
				if err != nil {
					me.Logger.Info("error with object", "path", child.FilePath(), "error", err)
					continue
				}
				if ofInterest {
					entries = append(entries, browseListingEntry{info: fi})
				}
				continue
			}
			ignored, err := me.IgnorePath(child.FilePath())
			if err != nil {
				me.Logger.Info("error with object", "path", child.FilePath(), "error", err)
				continue
			}
			if ignored {
				continue
			}
			if childCount := me.objectChildCount(child); childCount != 0 {
				entries = append(entries, browseListingEntry{info: fi, childCount: childCount})
			}
		}
		return entries, nil
	})
	if err != nil {
		return nil, err
	}
	return value.([]browseListingEntry), nil
}

// Returns all the upnpav objects in a directory.
func (me *contentDirectoryService) readContainer(
	o object,
	host, userAgent string,
) (ret []interface{}, err error) {
	ret, _, err = me.readContainerPage(o, host, userAgent, 0, 0)
	return
}

// readContainerPage returns the upnpav objects of the entries from start, at
// most count of them (0: all), and the number of entries. Only these entries'
// objects are made, so only their files are probed. An entry whose object can't
// be made is left out of the page; total still counts it.
func (me *contentDirectoryService) readContainerPage(
	o object,
	host, userAgent string,
	start, count int,
) (ret []interface{}, total int, err error) {
	entries, err := me.containerListing(o)
	if err != nil {
		return
	}
	sfis := sortableFileInfoSlice{
		// TODO(anacrolix): Dig up why this special cast was added.
		FoldersLast:   strings.Contains(userAgent, `AwoX/1.1`),
		fileInfoSlice: make([]fs.FileInfo, 0, len(entries)),
	}
	childCounts := make(map[string]int)
	for _, entry := range entries {
		sfis.fileInfoSlice = append(sfis.fileInfoSlice, entry.info)
		if entry.info.IsDir() {
			childCounts[entry.info.Name()] = entry.childCount
		}
	}
	sort.Sort(sfis)
	page := sfis.fileInfoSlice
	total = len(page)
	start = min(max(start, 0), total)
	page = page[start:]
	if count > 0 && count < len(page) {
		page = page[:count]
	}
	for _, fi := range page {
		child := object{path.Join(o.Path, fi.Name()), me.RootObjectPath}
		if fi.IsDir() {
			ret = append(ret, folderObject(child, fi, childCounts[fi.Name()]))
			continue
		}
		obj, err := me.cdsObjectToUpnpavObject(child, fi, host, userAgent)
		if err != nil {
			me.Logger.Info("error with object", "path", child.FilePath(), "error", err)
			continue
		}
		if obj != nil {
			ret = append(ret, obj)
		}
	}
	return
}

type browse struct {
	ObjectID       string
	BrowseFlag     string
	Filter         string
	StartingIndex  int
	RequestedCount int
}

// ContentDirectory object from ObjectID.
func (me *contentDirectoryService) objectFromID(id string) (o object, err error) {
	o.Path, err = url.QueryUnescape(id)
	if err != nil {
		return
	}
	if o.Path == "0" {
		o.Path = "./"
	}
	o.Path = path.Clean(o.Path)
	o.RootObjectPath = me.RootObjectPath
	return
}

func (me *contentDirectoryService) Handle(action string, argsXML []byte, r *http.Request) ([][2]string, error) {
	host := r.Host
	userAgent := r.UserAgent()
	switch action {
	case "GetSystemUpdateID":
		return [][2]string{
			{"Id", me.updateIDString()},
		}, nil
	case "GetSortCapabilities":
		return [][2]string{
			{"SortCaps", "dc:title"},
		}, nil
	case "Browse":
		var browse browse
		if err := xml.Unmarshal([]byte(argsXML), &browse); err != nil {
			return nil, err
		}
		obj, err := me.objectFromID(browse.ObjectID)
		if err != nil {
			return nil, upnp.Errorf(upnpav.NoSuchObjectErrorCode, "%s", err.Error())
		}
		switch browse.BrowseFlag {
		case "BrowseDirectChildren":
			var objs []interface{}
			var totalMatches int
			if me.OnBrowseDirectChildren == nil {
				objs, totalMatches, err = me.readContainerPage(obj, host, userAgent, browse.StartingIndex, browse.RequestedCount)
			} else {
				objs, err = me.OnBrowseDirectChildren(obj.Path, obj.RootObjectPath, host, userAgent)
				totalMatches = len(objs)
				objs = objs[min(max(browse.StartingIndex, 0), len(objs)):]
				if browse.RequestedCount > 0 && browse.RequestedCount < len(objs) {
					objs = objs[:browse.RequestedCount]
				}
			}
			if err != nil {
				return nil, upnp.Errorf(upnpav.NoSuchObjectErrorCode, "%s", err.Error())
			}
			result, err := xml.Marshal(objs)
			if err != nil {
				return nil, err
			}
			return [][2]string{
				{"Result", didl_lite(string(result))},
				{"NumberReturned", fmt.Sprint(len(objs))},
				{"TotalMatches", fmt.Sprint(totalMatches)},
				{"UpdateID", me.updateIDString()},
			}, nil
		case "BrowseMetadata":
			var ret interface{}
			var err error
			if me.OnBrowseMetadata == nil {
				var fileInfo fs.FileInfo
				fileInfo, err = fs.Stat(me.FS, obj.FilePath())
				if err != nil {
					if os.IsNotExist(err) {
						return nil, &upnp.Error{
							Code: upnpav.NoSuchObjectErrorCode,
							Desc: err.Error(),
						}
					}
					return nil, err
				}
				ret, err = me.cdsObjectToUpnpavObject(obj, fileInfo, host, userAgent)
			} else {
				ret, err = me.OnBrowseMetadata(obj.Path, obj.RootObjectPath, host, userAgent)
			}
			if err != nil {
				return nil, err
			}
			buf, err := xml.Marshal(ret)
			if err != nil {
				return nil, err
			}
			return [][2]string{
				{"Result", didl_lite(func() string { return string(buf) }())},
				{"NumberReturned", "1"},
				{"TotalMatches", "1"},
				{"UpdateID", me.updateIDString()},
			}, nil
		default:
			return nil, upnp.Errorf(
				upnp.ArgumentValueInvalidErrorCode,
				"unhandled browse flag: %v",
				browse.BrowseFlag,
			)
		}
	case "GetSearchCapabilities":
		return [][2]string{
			{"SearchCaps", ""},
		}, nil
	// Samsung Extensions
	case "X_GetFeatureList":
		// TODO: make it dependable on model
		// https://github.com/1100101/minidlna/blob/ca6dbba18390ad6f8b8d7b7dbcf797dbfd95e2db/upnpsoap.c#L2153-L2199
		return [][2]string{
			{"FeatureList", `<Features xmlns="urn:schemas-upnp-org:av:avs" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:schemaLocation="urn:schemas-upnp-org:av:avs http://www.upnp.org/schemas/av/avs.xsd">
	<Feature name="samsung.com_BASICVIEW" version="1">
		<container id="0" type="object.item.audioItem"/> // "A"
		<container id="0" type="object.item.videoItem"/> // "V"
		<container id="0" type="object.item.imageItem"/> // "I"
	</Feature>
</Features>`},
		}, nil
	case "X_SetBookmark":
		// just ignore
		return [][2]string{}, nil
	default:
		return nil, upnp.InvalidActionError
	}
}

// Represents a ContentDirectory object.
type object struct {
	Path           string // The cleaned, absolute path for the object relative to the server.
	RootObjectPath string
}

func (me *contentDirectoryService) isOfInterest(
	cdsObject object,
	fileInfo fs.FileInfo,
) (ret bool, err error) {
	return me.isOfInterestBelow(cdsObject, fileInfo, nil)
}

// isOfInterestBelow is isOfInterest for an entry found while searching the
// directories in ancestors, which is used to stop at symlink loops.
func (me *contentDirectoryService) isOfInterestBelow(
	cdsObject object,
	fileInfo fs.FileInfo,
	ancestors []fs.FileInfo,
) (ret bool, err error) {
	entryFilePath := cdsObject.FilePath()
	ignored, err := me.IgnorePath(entryFilePath)
	if err != nil {
		return
	}
	if ignored {
		return
	}
	isDmsMetadata := strings.HasSuffix(entryFilePath, dmsMetadataSuffix)
	if !fileInfo.IsDir() && me.AllowDynamicStreams && isDmsMetadata {
		return true, nil
	}

	if fileInfo.IsDir() {
		if len(ancestors) == 0 {
			return me.objectHasChildren(cdsObject, fileInfo)
		}
		return me.objectHasChildrenBelow(cdsObject, fileInfo, ancestors)
	}
	if !fileInfo.Mode().IsRegular() {
		me.Logger.Info("ignored: non-regular file", "path", cdsObject.FilePath())
		return
	}
	return me.isMediaFile(entryFilePath)
}

// isOfInterestFile is isOfInterest for an entry known to be a regular file
// (from a directory listing), without a stat.
func (me *contentDirectoryService) isOfInterestFile(cdsObject object) (ret bool, err error) {
	entryFilePath := cdsObject.FilePath()
	ignored, err := me.IgnorePath(entryFilePath)
	if err != nil || ignored {
		return
	}
	if me.AllowDynamicStreams && strings.HasSuffix(entryFilePath, dmsMetadataSuffix) {
		return true, nil
	}
	return me.isMediaFile(entryFilePath)
}

func (me *contentDirectoryService) isMediaFile(entryFilePath string) (bool, error) {
	mimeType, err := MimeTypeByPath(me.FS, entryFilePath)
	if err != nil {
		return false, err
	}
	return mimeType.IsMedia(), nil
}

// Returns the number of children this object has, such as for a container.
func (cds *contentDirectoryService) objectChildCount(me object) int {
	value, _ := cds.browseCache.get(browseCacheKey{browseCacheChildCount, me.Path}, func() (any, error) {
		return cds.countChildren(me), nil
	})
	return value.(int)
}

func (cds *contentDirectoryService) countChildren(me object) (count int) {
	fileInfoSlice, err := me.readDir(cds.FS)
	if err != nil {
		return
	}
	for _, fi := range fileInfoSlice {
		child := object{path.Join(me.Path, fi.Name()), cds.RootObjectPath}
		isChild, err := cds.isOfInterest(child, fi)
		if err != nil {
			cds.Logger.Info("error with object", "path", child.FilePath(), "error", err)
			continue
		}

		if isChild {
			count++
		}
	}
	return
}

// Returns true if a recursive search for playable items in the provided
// directory succeeds. Returns true on first hit.
func (me *contentDirectoryService) objectHasChildren(
	cdsObject object,
	fileInfo fs.FileInfo,
) (ret bool, err error) {
	// Only a search from the top is cached: below, the result depends on the
	// ancestors (a loop back to one of them finds nothing).
	value, err := me.browseCache.get(browseCacheKey{browseCacheHasChildren, cdsObject.Path}, func() (any, error) {
		return me.objectHasChildrenBelow(cdsObject, fileInfo, nil)
	})
	if err != nil {
		return false, err
	}
	return value.(bool), nil
}

// objectHasChildrenBelow is objectHasChildren for a directory found while
// searching the directories in ancestors. Directory symlinks are followed, so a
// directory that is one of its own ancestors is a loop and has nothing new to
// find. Without this check, two symlinks back to an ancestor make the search
// exponential.
func (me *contentDirectoryService) objectHasChildrenBelow(
	cdsObject object,
	fileInfo fs.FileInfo,
	ancestors []fs.FileInfo,
) (ret bool, err error) {
	if !fileInfo.IsDir() {
		panic("Expected directory")
	}
	for _, ancestor := range ancestors {
		if os.SameFile(ancestor, fileInfo) {
			return false, nil
		}
	}
	ancestors = append(ancestors[:len(ancestors):len(ancestors)], fileInfo)

	// The listing's entry types spare a stat for each regular file: in a folder
	// of tracks, only directories and symlinks need one. On a network mount, the
	// stats were most of the cost of browsing a folder of folders.
	entries, err := fs.ReadDir(me.FS, cdsObject.Path)
	if err != nil {
		return
	}
	for _, entry := range entries {
		child := object{path.Join(cdsObject.Path, entry.Name()), me.RootObjectPath}
		var isCdsObj bool
		if entry.Type().IsRegular() {
			isCdsObj, err = me.isOfInterestFile(child)
		} else {
			fi, statErr := fs.Stat(me.FS, child.Path)
			if statErr != nil {
				// A broken symlink: neither a directory nor a regular file.
				continue
			}
			isCdsObj, err = me.isOfInterestBelow(child, fi, ancestors)
		}
		if err != nil {
			return false, err
		}
		if isCdsObj {
			// Return on first hit. We don't want a full library scan.
			return true, nil
		}
	}
	return
}

// Returns the actual local filesystem path for the object.
func (o *object) FilePath() string {
	return path.Join(o.RootObjectPath, path.Clean(o.Path))
}

// Returns the ObjectID for the object. This is used in various ContentDirectory actions.
func (o object) ID() string {
	if len(o.Path) == 1 {
		return "0"
	}
	return url.QueryEscape(o.Path)
}

func (o *object) IsRoot() bool {
	return o.Path == "./"
}

// Returns the object's parent ObjectID. Fortunately it can be deduced from the
// ObjectID (for now).
func (o object) ParentID() string {
	if o.IsRoot() {
		return "-1"
	}
	o.Path = path.Dir(o.Path)
	return o.ID()
}

// This function exists rather than just calling fs.ReadDir because I want to
// stat(), not lstat() each entry, so symlinks are listed as what they point to
// (#191).
func (o *object) readDir(fsys fs.FS) (fis []fs.FileInfo, err error) {
	dirFile, err := fs.ReadDir(fsys, o.Path)
	if err != nil {
		return
	}
	fis = make([]fs.FileInfo, 0, len(dirFile))
	for _, file := range dirFile {
		fi, err := fs.Stat(fsys, path.Join(o.Path, file.Name()))
		if err != nil {
			fi, _ = file.Info()
		}
		if fi == nil {
			continue
		}
		fis = append(fis, fi)
	}
	return
}

type sortableFileInfoSlice struct {
	fileInfoSlice []fs.FileInfo
	FoldersLast   bool
}

func (me sortableFileInfoSlice) Len() int {
	return len(me.fileInfoSlice)
}

func (me sortableFileInfoSlice) Less(i, j int) bool {
	if me.fileInfoSlice[i].IsDir() && !me.fileInfoSlice[j].IsDir() {
		return !me.FoldersLast
	}
	if !me.fileInfoSlice[i].IsDir() && me.fileInfoSlice[j].IsDir() {
		return me.FoldersLast
	}
	return strings.ToLower(me.fileInfoSlice[i].Name()) < strings.ToLower(me.fileInfoSlice[j].Name())
}

func (me sortableFileInfoSlice) Swap(i, j int) {
	me.fileInfoSlice[i], me.fileInfoSlice[j] = me.fileInfoSlice[j], me.fileInfoSlice[i]
}
