#import <Foundation/Foundation.h>
#import <AppKit/AppKit.h>
#import <Photos/Photos.h>
#import <CoreLocation/CoreLocation.h>
#import <CoreImage/CoreImage.h>
#import <CoreGraphics/CoreGraphics.h>
#import <ImageIO/ImageIO.h>
#import <dispatch/dispatch.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include "original_export_darwin.h"

static NSString *pcString(NSString *value) {
  return value == nil ? @"" : value;
}

static NSString *pcDate(NSDate *date) {
  if (date == nil) {
    return @"";
  }
  static NSISO8601DateFormatter *formatter = nil;
  static dispatch_once_t onceToken;
  dispatch_once(&onceToken, ^{
    formatter = [[NSISO8601DateFormatter alloc] init];
    formatter.formatOptions = NSISO8601DateFormatWithInternetDateTime | NSISO8601DateFormatWithFractionalSeconds;
    formatter.timeZone = [NSTimeZone timeZoneWithName:@"UTC"];
  });
  return [formatter stringFromDate:date];
}

static NSString *pcMediaType(PHAssetMediaType mediaType) {
  switch (mediaType) {
    case PHAssetMediaTypeImage:
      return @"image";
    case PHAssetMediaTypeVideo:
      return @"video";
    case PHAssetMediaTypeAudio:
      return @"audio";
    case PHAssetMediaTypeUnknown:
    default:
      return @"unknown";
  }
}

static NSString *pcResourceType(PHAssetResourceType resourceType) {
  switch (resourceType) {
    case PHAssetResourceTypePhoto:
      return @"photo";
    case PHAssetResourceTypeVideo:
      return @"video";
    case PHAssetResourceTypeAudio:
      return @"audio";
    case PHAssetResourceTypeAlternatePhoto:
      return @"alternate_photo";
    case PHAssetResourceTypeFullSizePhoto:
      return @"full_size_photo";
    case PHAssetResourceTypeFullSizeVideo:
      return @"full_size_video";
    case PHAssetResourceTypeAdjustmentData:
      return @"adjustment_data";
    case PHAssetResourceTypeAdjustmentBasePhoto:
      return @"adjustment_base_photo";
    case PHAssetResourceTypePairedVideo:
      return @"paired_video";
    case PHAssetResourceTypeFullSizePairedVideo:
      return @"full_size_paired_video";
    case PHAssetResourceTypeAdjustmentBasePairedVideo:
      return @"adjustment_base_paired_video";
    case PHAssetResourceTypeAdjustmentBaseVideo:
      return @"adjustment_base_video";
    case PHAssetResourceTypePhotoProxy:
      return @"photo_proxy";
    default:
      return [NSString stringWithFormat:@"resource_type_%ld", (long)resourceType];
  }
}

static NSString *pcAuthorizationStatus(PHAuthorizationStatus status) {
  switch (status) {
    case PHAuthorizationStatusNotDetermined:
      return @"not_determined";
    case PHAuthorizationStatusRestricted:
      return @"restricted";
    case PHAuthorizationStatusDenied:
      return @"denied";
    case PHAuthorizationStatusAuthorized:
      return @"authorized";
    case PHAuthorizationStatusLimited:
      return @"limited";
    default:
      return [NSString stringWithFormat:@"status_%ld", (long)status];
  }
}

static char *pcCopyCString(NSString *value) {
  const char *utf8 = [pcString(value) UTF8String];
  if (utf8 == NULL) {
    utf8 = "";
  }
  return strdup(utf8);
}

static void pcSetError(char **errorOut, NSString *message) {
  if (errorOut == NULL) {
    return;
  }
  *errorOut = pcCopyCString(message);
}

static BOOL pcEnsureParentDirectory(NSURL *url, char **errorOut) {
  NSURL *parent = [url URLByDeletingLastPathComponent];
  if (parent == nil) {
    pcSetError(errorOut, @"missing destination parent directory");
    return NO;
  }
  NSError *error = nil;
  if (![[NSFileManager defaultManager] createDirectoryAtURL:parent withIntermediateDirectories:YES attributes:nil error:&error]) {
    pcSetError(errorOut, [NSString stringWithFormat:@"create destination directory: %@", error.localizedDescription]);
    return NO;
  }
  return YES;
}

static id pcJSONSafe(id value) {
  if (value == nil || value == (id)kCFNull) {
    return [NSNull null];
  }
  if ([value isKindOfClass:[NSString class]] || [value isKindOfClass:[NSNumber class]] || [value isKindOfClass:[NSNull class]]) {
    return value;
  }
  if ([value isKindOfClass:[NSArray class]]) {
    NSMutableArray *out = [NSMutableArray array];
    for (id item in (NSArray *)value) {
      [out addObject:pcJSONSafe(item)];
    }
    return out;
  }
  if ([value isKindOfClass:[NSDictionary class]]) {
    NSMutableDictionary *out = [NSMutableDictionary dictionary];
    for (id key in (NSDictionary *)value) {
      NSString *stringKey = [key isKindOfClass:[NSString class]] ? key : [key description];
      out[stringKey] = pcJSONSafe([(NSDictionary *)value objectForKey:key]);
    }
    return out;
  }
  return [value description];
}

static BOOL pcWaitForAuthorization(dispatch_semaphore_t semaphore, void *exportControl) {
  uint64_t deadline = clock_gettime_nsec_np(CLOCK_UPTIME_RAW) + 15 * NSEC_PER_SEC;
  BOOL ready = NO;
  while (!photoscrawl_export_cancelled(exportControl) &&
         (exportControl != NULL || clock_gettime_nsec_np(CLOCK_UPTIME_RAW) < deadline)) {
    if (dispatch_semaphore_wait(semaphore, dispatch_time(DISPATCH_TIME_NOW, 50 * NSEC_PER_MSEC)) == 0) {
      ready = YES;
      break;
    }
  }
  dispatch_release(semaphore);
  return ready;
}

static PHAuthorizationStatus pcEnsureAuthorized(void *exportControl) {
  if (photoscrawl_export_cancelled(exportControl)) return PHAuthorizationStatusNotDetermined;
  // macOS Photos exposes asset fetch access through ReadWrite; AddOnly cannot
  // enumerate the library. This bridge still only calls fetch/read APIs.
  __block PHAuthorizationStatus status = [PHPhotoLibrary authorizationStatusForAccessLevel:PHAccessLevelReadWrite];
  if (status == PHAuthorizationStatusNotDetermined) {
    dispatch_semaphore_t semaphore = dispatch_semaphore_create(0);
    dispatch_retain(semaphore);
    [PHPhotoLibrary requestAuthorizationForAccessLevel:PHAccessLevelReadWrite handler:^(PHAuthorizationStatus requestedStatus) {
      status = requestedStatus;
      dispatch_semaphore_signal(semaphore);
      dispatch_release(semaphore);
    }];
    if (!pcWaitForAuthorization(semaphore, exportControl)) {
      return PHAuthorizationStatusNotDetermined;
    }
  }

  return status;
}

static NSDictionary *pcLocationDictionary(CLLocation *location) {
  if (location == nil) {
    return nil;
  }
  NSMutableDictionary *out = [NSMutableDictionary dictionary];
  out[@"latitude"] = @(location.coordinate.latitude);
  out[@"longitude"] = @(location.coordinate.longitude);
  out[@"altitude"] = @(location.altitude);
  out[@"horizontal_accuracy"] = @(location.horizontalAccuracy);
  return out;
}

static NSArray *pcResources(PHAsset *asset) {
  NSMutableArray *out = [NSMutableArray array];
  for (PHAssetResource *resource in [PHAssetResource assetResourcesForAsset:asset]) {
    NSMutableDictionary *entry = [NSMutableDictionary dictionary];
    entry[@"source_identifier"] = [NSString stringWithFormat:@"photokit_resource_type:%ld", (long)resource.type];
    entry[@"type"] = pcResourceType(resource.type);
    entry[@"uti"] = pcString(resource.uniformTypeIdentifier);
    entry[@"original_filename"] = pcString(resource.originalFilename);
    entry[@"availability"] = @"unknown";
    entry[@"metadata"] = @{
      @"asset_local_identifier": pcString(resource.assetLocalIdentifier),
      @"content_availability_source": @"photokit_metadata_only"
    };
    [out addObject:entry];
  }
  return out;
}

static NSInteger pcOriginalResourceRank(PHAssetResourceType type) {
  switch (type) {
    case PHAssetResourceTypeFullSizePhoto:
      return 1;
    case PHAssetResourceTypeFullSizeVideo:
      return 1;
    case PHAssetResourceTypePhoto:
      return 2;
    case PHAssetResourceTypeVideo:
      return 2;
    case PHAssetResourceTypeAlternatePhoto:
      return 3;
    case PHAssetResourceTypeAdjustmentBasePhoto:
      return 4;
    default:
      return 100;
  }
}

static PHAssetResource *pcPreferredOriginalResource(PHAsset *asset) {
  PHAssetResource *best = nil;
  NSInteger bestRank = 1000;
  for (PHAssetResource *resource in [PHAssetResource assetResourcesForAsset:asset]) {
    NSInteger rank = pcOriginalResourceRank(resource.type);
    if (rank < bestRank) {
      best = resource;
      bestRank = rank;
    }
  }
  return bestRank < 100 ? best : nil;
}

static void pcIndexCollectionPaths(PHFetchResult<PHCollection *> *collections,
                                   NSArray<NSString *> *parentTitles,
                                   NSMutableDictionary *folderPaths,
                                   NSMutableSet *visitedLists) {
  [collections enumerateObjectsUsingBlock:^(PHCollection *collection, NSUInteger idx, BOOL *stop) {
    if ([collection isKindOfClass:[PHCollectionList class]]) {
      PHCollectionList *list = (PHCollectionList *)collection;
      NSString *listID = pcString(list.localIdentifier);
      if ([visitedLists containsObject:listID]) {
        return;
      }
      [visitedLists addObject:listID];
      NSMutableArray<NSString *> *childTitles = [NSMutableArray arrayWithArray:parentTitles];
      if (list.localizedTitle.length > 0) {
        [childTitles addObject:list.localizedTitle];
      }
      PHFetchResult<PHCollection *> *children = [PHCollection fetchCollectionsInCollectionList:list options:nil];
      pcIndexCollectionPaths(children, childTitles, folderPaths, visitedLists);
      return;
    }
    if ([collection isKindOfClass:[PHAssetCollection class]]) {
      NSString *collectionID = pcString(collection.localIdentifier);
      folderPaths[collectionID] = [parentTitles componentsJoinedByString:@" / "];
    }
  }];
}

static NSDictionary *pcCollectionFolderPaths(void) {
  NSMutableDictionary *out = [NSMutableDictionary dictionary];
  NSMutableSet *visitedLists = [NSMutableSet set];
  PHFetchResult<PHCollection *> *topLevel = [PHCollectionList fetchTopLevelUserCollectionsWithOptions:nil];
  pcIndexCollectionPaths(topLevel, @[], out, visitedLists);
  return out;
}

static NSDictionary *pcAlbumDictionary(PHAssetCollection *collection, NSDictionary *folderPaths) {
  return @{
    @"album_id": pcString(collection.localIdentifier),
    @"album_title": pcString(collection.localizedTitle),
    @"album_kind": [NSString stringWithFormat:@"album:%ld:%ld", (long)collection.assetCollectionType, (long)collection.assetCollectionSubtype],
    @"folder_path": pcString(folderPaths[pcString(collection.localIdentifier)])
  };
}

static void pcAddAlbum(NSMutableArray *albums, NSMutableSet *albumIDs, NSDictionary *album) {
  NSString *albumID = pcString(album[@"album_id"]);
  if ([albumIDs containsObject:albumID]) {
    return;
  }
  [albumIDs addObject:albumID];
  [albums addObject:album];
}

static void pcIndexCollectionMemberships(PHFetchResult<PHAssetCollection *> *collections,
                                         NSDictionary *folderPaths,
                                         NSMutableDictionary *membershipsByAssetID) {
  [collections enumerateObjectsUsingBlock:^(PHAssetCollection *collection, NSUInteger idx, BOOL *stop) {
    NSDictionary *album = pcAlbumDictionary(collection, folderPaths);
    PHFetchOptions *assetOptions = [[PHFetchOptions alloc] init];
    assetOptions.includeAssetSourceTypes = PHAssetSourceTypeUserLibrary |
        PHAssetSourceTypeCloudShared | PHAssetSourceTypeiTunesSynced;
    PHFetchResult<PHAsset *> *assets = [PHAsset fetchAssetsInAssetCollection:collection options:assetOptions];
    [assets enumerateObjectsUsingBlock:^(PHAsset *asset, NSUInteger assetIdx, BOOL *assetStop) {
      NSString *assetID = pcString(asset.localIdentifier);
      NSMutableArray *memberships = membershipsByAssetID[assetID];
      if (memberships == nil) {
        memberships = [NSMutableArray array];
        membershipsByAssetID[assetID] = memberships;
      }
      [memberships addObject:album];
    }];
  }];
}

static NSDictionary *pcAlbumsByAssetID(NSDictionary *folderPaths) {
  NSMutableDictionary *out = [NSMutableDictionary dictionary];
  PHFetchResult<PHAssetCollection *> *albumCollections = [PHAssetCollection
      fetchAssetCollectionsWithType:PHAssetCollectionTypeAlbum
      subtype:PHAssetCollectionSubtypeAny
      options:nil];
  pcIndexCollectionMemberships(albumCollections, folderPaths, out);
  PHFetchResult<PHAssetCollection *> *sharedCollections = [PHAssetCollection
      fetchAssetCollectionsWithType:PHAssetCollectionTypeAlbum
      subtype:PHAssetCollectionSubtypeAlbumCloudShared
      options:nil];
  pcIndexCollectionMemberships(sharedCollections, folderPaths, out);
  PHFetchResult<PHAssetCollection *> *smartCollections = [PHAssetCollection
      fetchAssetCollectionsWithType:PHAssetCollectionTypeSmartAlbum
      subtype:PHAssetCollectionSubtypeAny
      options:nil];
  pcIndexCollectionMemberships(smartCollections, folderPaths, out);
  return out;
}

static NSArray *pcAlbums(NSArray *knownAlbums) {
  NSMutableArray *out = [NSMutableArray array];
  NSMutableSet *albumIDs = [NSMutableSet set];
  for (NSDictionary *album in knownAlbums) {
    pcAddAlbum(out, albumIDs, album);
  }
  [out sortUsingComparator:^NSComparisonResult(NSDictionary *left, NSDictionary *right) {
    return [pcString(left[@"album_id"]) compare:pcString(right[@"album_id"])];
  }];
  return out;
}

static NSDictionary *pcAssetDictionary(PHAsset *asset, NSArray *knownAlbums) {
  NSMutableDictionary *entry = [NSMutableDictionary dictionary];
  entry[@"local_identifier"] = pcString(asset.localIdentifier);
  entry[@"media_type"] = pcMediaType(asset.mediaType);
  entry[@"media_subtypes"] = [NSString stringWithFormat:@"%lu", (unsigned long)asset.mediaSubtypes];
  entry[@"creation_date"] = pcDate(asset.creationDate);
  entry[@"modification_date"] = pcDate(asset.modificationDate);
  entry[@"added_date"] = @"";
  entry[@"timezone_name"] = pcString([NSTimeZone localTimeZone].name);
  entry[@"width"] = @((long long)asset.pixelWidth);
  entry[@"height"] = @((long long)asset.pixelHeight);
  entry[@"duration_seconds"] = @(asset.duration);
  entry[@"favorite"] = @(asset.favorite);
  entry[@"hidden"] = @(asset.hidden);
  if (@available(macOS 10.15, *)) {
    entry[@"burst_identifier"] = pcString(asset.burstIdentifier);
    entry[@"represents_burst"] = @(asset.representsBurst);
  } else {
    entry[@"burst_identifier"] = @"";
    entry[@"represents_burst"] = @NO;
  }
  NSDictionary *location = pcLocationDictionary(asset.location);
  if (location != nil) {
    entry[@"location"] = location;
  }
  entry[@"resources"] = pcResources(asset);
  entry[@"albums"] = pcAlbums(knownAlbums);
  entry[@"metadata"] = @{
    @"photokit_local_identifier": pcString(asset.localIdentifier),
    @"source_type": @((long long)asset.sourceType)
  };
  return entry;
}

static PHFetchOptions *pcLibraryFetchOptions(void) {
  PHFetchOptions *options = [[PHFetchOptions alloc] init];
  options.includeHiddenAssets = YES;
  options.wantsIncrementalChangeDetails = NO;
  options.includeAssetSourceTypes = PHAssetSourceTypeUserLibrary |
      PHAssetSourceTypeCloudShared | PHAssetSourceTypeiTunesSynced;
  if (@available(macOS 10.15, *)) {
    options.includeAllBurstAssets = YES;
  }
  return options;
}

static char *pcCopyJSON(id object, NSString *what, char **errorOut) {
  NSError *jsonError = nil;
  NSData *data = [NSJSONSerialization dataWithJSONObject:object options:0 error:&jsonError];
  if (data == nil) {
    pcSetError(errorOut, [NSString stringWithFormat:@"encode %@: %@", what, jsonError.localizedDescription]);
    return NULL;
  }
  char *json = malloc(data.length + 1);
  if (json == NULL) {
    pcSetError(errorOut, [NSString stringWithFormat:@"allocate %@", what]);
    return NULL;
  }
  memcpy(json, data.bytes, data.length);
  json[data.length] = '\0';
  return json;
}

char *photoscrawl_photokit_snapshot(const char *libraryPath, char **errorOut) {
  @autoreleasepool {
    if (errorOut != NULL) {
      *errorOut = NULL;
    }
    @try {
      if (!@available(macOS 10.15, *)) {
        pcSetError(errorOut, @"PhotoKit crawl requires macOS 10.15 or newer");
        return NULL;
      }

      NSString *path = libraryPath == NULL ? @"" : [NSString stringWithUTF8String:libraryPath];
      BOOL isDirectory = NO;
      if (path.length == 0 || ![[NSFileManager defaultManager] fileExistsAtPath:path isDirectory:&isDirectory] || !isDirectory) {
        pcSetError(errorOut, [NSString stringWithFormat:@"Photos library path does not exist or is not a directory: %@", path]);
        return NULL;
      }

      PHAuthorizationStatus status = pcEnsureAuthorized(NULL);
      if (status != PHAuthorizationStatusAuthorized && status != PHAuthorizationStatusLimited) {
        pcSetError(errorOut, [NSString stringWithFormat:@"Photos access is %@ for this process", pcAuthorizationStatus(status)]);
        return NULL;
      }

      PHFetchOptions *options = pcLibraryFetchOptions();
      options.sortDescriptors = @[
        [NSSortDescriptor sortDescriptorWithKey:@"creationDate" ascending:YES]
      ];

      PHFetchResult<PHAsset *> *fetch = [PHAsset fetchAssetsWithOptions:options];
      NSDictionary *folderPaths = pcCollectionFolderPaths();
      NSDictionary *albumsByAssetID = pcAlbumsByAssetID(folderPaths);
      NSMutableArray *assets = [NSMutableArray arrayWithCapacity:fetch.count];
      [fetch enumerateObjectsUsingBlock:^(PHAsset *asset, NSUInteger idx, BOOL *stop) {
        NSArray *albums = albumsByAssetID[pcString(asset.localIdentifier)];
        [assets addObject:pcAssetDictionary(asset, albums == nil ? @[] : albums)];
      }];
      [assets sortUsingComparator:^NSComparisonResult(NSDictionary *left, NSDictionary *right) {
        return [pcString(left[@"local_identifier"]) compare:pcString(right[@"local_identifier"])];
      }];

      NSBundle *photosBundle = [NSBundle bundleWithIdentifier:@"com.apple.Photos"];
      NSString *photosVersion = [photosBundle objectForInfoDictionaryKey:@"CFBundleShortVersionString"];
      NSMutableDictionary *snapshot = [NSMutableDictionary dictionary];
      snapshot[@"library_path"] = path;
      snapshot[@"provider"] = @"photokit";
      snapshot[@"photos_version"] = pcString(photosVersion);
      snapshot[@"authorization_status"] = pcAuthorizationStatus(status);
      snapshot[@"metadata"] = @{
        @"source": @"PHPhotoLibrary.sharedPhotoLibrary",
        @"requested_library_path": path,
        @"library_path_note": @"PhotoKit enumerates the active system Photos library; this path is recorded as the requested source."
      };
      snapshot[@"assets"] = assets;
      return pcCopyJSON(snapshot, @"PhotoKit snapshot", errorOut);
    } @catch (NSException *exception) {
      pcSetError(errorOut, [NSString stringWithFormat:@"PhotoKit snapshot failed with %@: %@",
          pcString(exception.name), pcString(exception.reason)]);
      return NULL;
    }
  }
}

// photoscrawl_photokit_absent returns the JSON array of the given local
// identifiers that PhotoKit no longer finds under the crawl's fetch options.
char *photoscrawl_photokit_absent(const char *identifiersJSON, char **errorOut) {
  @autoreleasepool {
    if (errorOut != NULL) {
      *errorOut = NULL;
    }
    @try {
      PHAuthorizationStatus status = [PHPhotoLibrary authorizationStatusForAccessLevel:PHAccessLevelReadWrite];
      if (status != PHAuthorizationStatusAuthorized) {
        pcSetError(errorOut, [NSString stringWithFormat:@"confirming deleted assets needs full Photos access; access is %@", pcAuthorizationStatus(status)]);
        return NULL;
      }
      NSData *input = [NSData dataWithBytes:identifiersJSON length:strlen(identifiersJSON)];
      NSError *jsonError = nil;
      id decoded = [NSJSONSerialization JSONObjectWithData:input options:0 error:&jsonError];
      if (![decoded isKindOfClass:[NSArray class]]) {
        pcSetError(errorOut, [NSString stringWithFormat:@"decode asset identifiers: %@", pcString(jsonError.localizedDescription)]);
        return NULL;
      }
      NSMutableArray<NSString *> *identifiers = [NSMutableArray array];
      for (id value in (NSArray *)decoded) {
        if ([value isKindOfClass:[NSString class]]) {
          [identifiers addObject:value];
        }
      }
      NSMutableSet<NSString *> *present = [NSMutableSet set];
      PHFetchResult<PHAsset *> *fetch = [PHAsset fetchAssetsWithLocalIdentifiers:identifiers options:pcLibraryFetchOptions()];
      [fetch enumerateObjectsUsingBlock:^(PHAsset *asset, NSUInteger idx, BOOL *stop) {
        [present addObject:pcString(asset.localIdentifier)];
      }];
      NSMutableArray<NSString *> *absent = [NSMutableArray array];
      for (NSString *identifier in identifiers) {
        if (![present containsObject:identifier]) {
          [absent addObject:identifier];
        }
      }
      return pcCopyJSON(absent, @"PhotoKit absent assets", errorOut);
    } @catch (NSException *exception) {
      pcSetError(errorOut, [NSString stringWithFormat:@"PhotoKit absence check failed with %@: %@",
          pcString(exception.name), pcString(exception.reason)]);
      return NULL;
    }
  }
}

void *photoscrawl_copy_original_resource(const char *localIdentifier, void *exportControl, char **errorOut) {
  NSString *identifier = localIdentifier == NULL ? @"" : [NSString stringWithUTF8String:localIdentifier];
  if (identifier.length == 0) {
    pcSetError(errorOut, @"asset identifier is required");
    return NULL;
  }
  PHAuthorizationStatus status = pcEnsureAuthorized(exportControl);
  if (photoscrawl_export_cancelled(exportControl)) {
    pcSetError(errorOut, @"export original resource canceled");
    return NULL;
  }
  if (status != PHAuthorizationStatusAuthorized && status != PHAuthorizationStatusLimited) {
    pcSetError(errorOut, [NSString stringWithFormat:@"Photos access is %@ for this process", pcAuthorizationStatus(status)]);
    return NULL;
  }
  PHFetchResult<PHAsset *> *fetch = [PHAsset fetchAssetsWithLocalIdentifiers:@[identifier] options:nil];
  if (photoscrawl_export_cancelled(exportControl)) {
    pcSetError(errorOut, @"export original resource canceled");
    return NULL;
  }
  PHAsset *asset = fetch.firstObject;
  if (asset == nil) {
    pcSetError(errorOut, @"PhotoKit asset not found");
    return NULL;
  }
  PHAssetResource *resource = pcPreferredOriginalResource(asset);
  if (resource == nil) {
    pcSetError(errorOut, @"PhotoKit asset has no supported original resource");
    return NULL;
  }
  return [resource retain];
}

@interface PCPreviewRequest : NSObject {
@public
  dispatch_semaphore_t completed;
  BOOL finished;
  NSImage *preview;
  NSDictionary *resultInfo;
}
- (void)complete:(NSImage *)result info:(NSDictionary *)info;
@end

@implementation PCPreviewRequest
- (id)init {
  if ((self = [super init])) {
    completed = dispatch_semaphore_create(0);
  }
  return self;
}
- (void)dealloc {
  [preview release];
  [resultInfo release];
  dispatch_release(completed);
  [super dealloc];
}
- (void)complete:(NSImage *)result info:(NSDictionary *)info {
  if ([info[PHImageResultIsDegradedKey] boolValue]) return;
  @synchronized(self) {
    if (finished) return;
    preview = [result retain];
    resultInfo = [info retain];
    finished = YES;
    dispatch_semaphore_signal(completed);
  }
}
@end

int photoscrawl_export_image_preview(const char *localIdentifier, const char *destinationPath, int maxDimension, int allowNetwork, void *exportControl, char **errorOut) {
  @autoreleasepool {
    if (errorOut != NULL) {
      *errorOut = NULL;
    }
    if (!@available(macOS 10.15, *)) {
      pcSetError(errorOut, @"PhotoKit preview export requires macOS 10.15 or newer");
      return 0;
    }
    if (photoscrawl_export_cancelled(exportControl)) {
      pcSetError(errorOut, @"PhotoKit preview request was cancelled");
      return 0;
    }

    NSString *identifier = localIdentifier == NULL ? @"" : [NSString stringWithUTF8String:localIdentifier];
    NSString *path = destinationPath == NULL ? @"" : [NSString stringWithUTF8String:destinationPath];
    if (identifier.length == 0 || path.length == 0) {
      pcSetError(errorOut, @"asset identifier and destination path are required");
      return 0;
    }

    PHAuthorizationStatus status = pcEnsureAuthorized(exportControl);
    if (photoscrawl_export_cancelled(exportControl)) {
      pcSetError(errorOut, @"PhotoKit preview request was cancelled");
      return 0;
    }
    if (status != PHAuthorizationStatusAuthorized && status != PHAuthorizationStatusLimited) {
      pcSetError(errorOut, [NSString stringWithFormat:@"Photos access is %@ for this process", pcAuthorizationStatus(status)]);
      return 0;
    }

    PHFetchResult<PHAsset *> *fetch = [PHAsset fetchAssetsWithLocalIdentifiers:@[identifier] options:nil];
    PHAsset *asset = fetch.firstObject;
    if (asset == nil) {
      pcSetError(errorOut, @"PhotoKit asset not found");
      return 0;
    }
    if (asset.mediaType != PHAssetMediaTypeImage) {
      pcSetError(errorOut, @"PhotoKit asset is not an image");
      return 0;
    }

    NSInteger boundedDimension = maxDimension;
    if (boundedDimension < 256 || boundedDimension > 2560) {
      boundedDimension = 1600;
    }
    CGFloat width = MAX((CGFloat)asset.pixelWidth, 1.0);
    CGFloat height = MAX((CGFloat)asset.pixelHeight, 1.0);
    CGFloat scale = MIN(1.0, (CGFloat)boundedDimension / MAX(width, height));
    CGSize targetSize = CGSizeMake(MAX(1.0, floor(width * scale)), MAX(1.0, floor(height * scale)));

    PHImageRequestOptions *options = [[PHImageRequestOptions alloc] init];
    options.synchronous = NO;
    options.deliveryMode = PHImageRequestOptionsDeliveryModeHighQualityFormat;
    options.resizeMode = PHImageRequestOptionsResizeModeExact;
    options.networkAccessAllowed = allowNetwork ? YES : NO;

    PCPreviewRequest *request = [[PCPreviewRequest alloc] init];
    PHImageRequestID requestID = [[PHImageManager defaultManager] requestImageForAsset:asset
                                                                                targetSize:targetSize
                                                                               contentMode:PHImageContentModeAspectFit
                                                                                   options:options
                                                                             resultHandler:^(NSImage *result, NSDictionary *info) {
      [request complete:result info:info];
    }];
    [options release];
    photoscrawl_export_register_image_request(exportControl, requestID);
    if (requestID == PHInvalidImageRequestID) {
      [request complete:nil info:nil];
    }
    // PhotoKit may never deliver a result for a stalled iCloud download, even
    // after cancelImageRequest, so poll and let cancellation end the wait. The
    // copied result handler keeps the request alive if it arrives later.
    while (dispatch_semaphore_wait(request->completed, dispatch_time(DISPATCH_TIME_NOW, 50 * NSEC_PER_MSEC)) != 0) {
      if (photoscrawl_export_cancelled(exportControl)) {
        [request release];
        pcSetError(errorOut, @"PhotoKit preview request was cancelled");
        return 0;
      }
    }
    NSImage *preview = nil;
    NSDictionary *resultInfo = nil;
    @synchronized(request) {
      preview = [request->preview retain];
      resultInfo = [request->resultInfo retain];
    }
    [request release];

    NSError *requestError = [resultInfo[PHImageErrorKey] retain];
    BOOL cancelled = [resultInfo[PHImageCancelledKey] boolValue];
    BOOL inCloud = [resultInfo[PHImageResultIsInCloudKey] boolValue];
    [resultInfo release];
    if (photoscrawl_export_cancelled(exportControl)) {
      [requestError release];
      [preview release];
      pcSetError(errorOut, @"PhotoKit preview request was cancelled");
      return 0;
    }
    if (requestError != nil) {
      pcSetError(errorOut, [NSString stringWithFormat:@"request PhotoKit preview: %@", requestError.localizedDescription]);
      [requestError release];
      [preview release];
      return 0;
    }
    [requestError release];
    if (cancelled) {
      pcSetError(errorOut, @"PhotoKit preview request was cancelled");
      [preview release];
      return 0;
    }
    if (preview == nil) {
      pcSetError(errorOut, inCloud ? @"PhotoKit preview requires iCloud network access" : @"PhotoKit returned no preview");
      return 0;
    }

    NSURL *destination = [NSURL fileURLWithPath:path];
    if (!pcEnsureParentDirectory(destination, errorOut)) {
      [preview release];
      return 0;
    }
    [[NSFileManager defaultManager] removeItemAtURL:destination error:nil];

    CGRect proposedRect = CGRectMake(0, 0, preview.size.width, preview.size.height);
    CGImageRef cgImage = [preview CGImageForProposedRect:&proposedRect context:nil hints:nil];
    if (cgImage == nil) {
      pcSetError(errorOut, @"render PhotoKit preview");
      [preview release];
      return 0;
    }
    CGImageDestinationRef imageDestination = CGImageDestinationCreateWithURL((__bridge CFURLRef)destination, CFSTR("public.jpeg"), 1, NULL);
    if (imageDestination == NULL) {
      pcSetError(errorOut, @"create PhotoKit preview destination");
      [preview release];
      return 0;
    }
    NSDictionary *properties = @{
      (NSString *)kCGImageDestinationLossyCompressionQuality: @0.85,
      (NSString *)kCGImagePropertyOrientation: @1
    };
    CGImageDestinationAddImage(imageDestination, cgImage, (__bridge CFDictionaryRef)properties);
    BOOL ok = CGImageDestinationFinalize(imageDestination);
    CFRelease(imageDestination);
    [preview release];
    if (!ok) {
      pcSetError(errorOut, @"write PhotoKit preview");
      return 0;
    }
    return 1;
  }
}

int photoscrawl_render_canonical_jpeg(const char *sourcePath, const char *destinationPath, double quality, char **errorOut) {
  @autoreleasepool {
    if (errorOut != NULL) {
      *errorOut = NULL;
    }
    NSString *source = sourcePath == NULL ? @"" : [NSString stringWithUTF8String:sourcePath];
    NSString *destinationPathString = destinationPath == NULL ? @"" : [NSString stringWithUTF8String:destinationPath];
    if (source.length == 0 || destinationPathString.length == 0) {
      pcSetError(errorOut, @"source and destination paths are required");
      return 0;
    }

    NSURL *sourceURL = [NSURL fileURLWithPath:source];
    NSURL *destinationURL = [NSURL fileURLWithPath:destinationPathString];
    if (!pcEnsureParentDirectory(destinationURL, errorOut)) {
      return 0;
    }

    CIImage *image = [CIImage imageWithContentsOfURL:sourceURL options:@{ kCIImageApplyOrientationProperty: @YES }];
    if (image == nil || CGRectIsEmpty(image.extent)) {
      pcSetError(errorOut, @"load source image for canonical render");
      return 0;
    }

    CIContext *context = [CIContext contextWithOptions:nil];
    CGImageRef cgImage = [context createCGImage:image fromRect:image.extent];
    if (cgImage == NULL) {
      pcSetError(errorOut, @"create canonical CGImage");
      return 0;
    }

    [[NSFileManager defaultManager] removeItemAtURL:destinationURL error:nil];
    CGImageDestinationRef destination = CGImageDestinationCreateWithURL((__bridge CFURLRef)destinationURL, CFSTR("public.jpeg"), 1, NULL);
    if (destination == NULL) {
      CGImageRelease(cgImage);
      pcSetError(errorOut, @"create JPEG destination");
      return 0;
    }

    double boundedQuality = quality;
    if (boundedQuality <= 0 || boundedQuality > 1) {
      boundedQuality = 0.92;
    }
    NSDictionary *properties = @{
      (NSString *)kCGImageDestinationLossyCompressionQuality: @(boundedQuality),
      (NSString *)kCGImagePropertyOrientation: @1
    };
    CGImageDestinationAddImage(destination, cgImage, (__bridge CFDictionaryRef)properties);
    BOOL ok = CGImageDestinationFinalize(destination);
    CFRelease(destination);
    CGImageRelease(cgImage);
    if (!ok) {
      pcSetError(errorOut, @"write canonical JPEG");
      return 0;
    }
    return 1;
  }
}

char *photoscrawl_image_metadata_json(const char *sourcePath, char **errorOut) {
  @autoreleasepool {
    if (errorOut != NULL) {
      *errorOut = NULL;
    }
    NSString *source = sourcePath == NULL ? @"" : [NSString stringWithUTF8String:sourcePath];
    if (source.length == 0) {
      pcSetError(errorOut, @"source path is required");
      return NULL;
    }
    NSURL *sourceURL = [NSURL fileURLWithPath:source];
    CGImageSourceRef imageSource = CGImageSourceCreateWithURL((__bridge CFURLRef)sourceURL, NULL);
    if (imageSource == NULL) {
      pcSetError(errorOut, @"open source image metadata");
      return NULL;
    }
    NSDictionary *properties = CFBridgingRelease(CGImageSourceCopyPropertiesAtIndex(imageSource, 0, NULL));
    CFRelease(imageSource);
    if (properties == nil) {
      properties = @{};
    }
    id safe = pcJSONSafe(properties);
    NSError *jsonError = nil;
    NSData *data = [NSJSONSerialization dataWithJSONObject:safe options:0 error:&jsonError];
    if (data == nil) {
      pcSetError(errorOut, [NSString stringWithFormat:@"encode image metadata: %@", jsonError.localizedDescription]);
      return NULL;
    }
    char *json = malloc(data.length + 1);
    if (json == NULL) {
      pcSetError(errorOut, @"allocate image metadata JSON");
      return NULL;
    }
    memcpy(json, data.bytes, data.length);
    json[data.length] = '\0';
    return json;
  }
}
