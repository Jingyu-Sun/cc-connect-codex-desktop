//go:build darwin && cgo

#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#import <CoreGraphics/CoreGraphics.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

enum {
    CCCodexAccessibilitySubmitted = 0,
    CCCodexAccessibilityPermission = 1,
    CCCodexAccessibilityWrongApp = 2,
    CCCodexAccessibilityNoFocus = 3,
    CCCodexAccessibilityWrongRole = 4,
    CCCodexAccessibilityDraft = 5,
    CCCodexAccessibilityInputFailed = 6,
};

static void ccSetDetail(char **detail, NSString *value) {
    if (detail == NULL) {
        return;
    }
    const char *utf8 = value.UTF8String;
    *detail = strdup(utf8 == NULL ? "unknown" : utf8);
}

static NSString *ccCopyAXString(AXUIElementRef element, CFStringRef attribute) {
    CFTypeRef value = NULL;
    AXError error = AXUIElementCopyAttributeValue(element, attribute, &value);
    if (error != kAXErrorSuccess || value == NULL) {
        return @"";
    }
    NSString *result = @"";
    if (CFGetTypeID(value) == CFStringGetTypeID()) {
        result = [NSString stringWithString:(__bridge NSString *)value];
    }
    CFRelease(value);
    return result;
}

static NSString *ccNormalizeComposerValue(NSString *value) {
    if (value.length == 0) {
        return @"";
    }
    NSMutableString *normalized = [NSMutableString stringWithString:value];
    for (NSString *invisible in @[@"\u200B", @"\u200C", @"\u200D", @"\u2060", @"\uFEFF"]) {
        [normalized replaceOccurrencesOfString:invisible
                                     withString:@""
                                        options:0
                                          range:NSMakeRange(0, normalized.length)];
    }
    return [normalized stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
}

static BOOL ccCopyAXRect(AXUIElementRef element, CGRect *rect) {
    CFTypeRef positionValue = NULL;
    CFTypeRef sizeValue = NULL;
    CGPoint position = CGPointZero;
    CGSize size = CGSizeZero;
    BOOL ok = AXUIElementCopyAttributeValue(element, kAXPositionAttribute, &positionValue) == kAXErrorSuccess &&
              positionValue != NULL && CFGetTypeID(positionValue) == AXValueGetTypeID() &&
              AXValueGetValue((AXValueRef)positionValue, kAXValueCGPointType, &position) &&
              AXUIElementCopyAttributeValue(element, kAXSizeAttribute, &sizeValue) == kAXErrorSuccess &&
              sizeValue != NULL && CFGetTypeID(sizeValue) == AXValueGetTypeID() &&
              AXValueGetValue((AXValueRef)sizeValue, kAXValueCGSizeType, &size);
    if (positionValue != NULL) CFRelease(positionValue);
    if (sizeValue != NULL) CFRelease(sizeValue);
    if (!ok) return NO;
    *rect = (CGRect){position, size};
    return YES;
}

static BOOL ccCopyAXInteger(AXUIElementRef element, CFStringRef attribute, NSInteger *result) {
    CFTypeRef value = NULL;
    if (AXUIElementCopyAttributeValue(element, attribute, &value) != kAXErrorSuccess ||
        value == NULL || CFGetTypeID(value) != CFNumberGetTypeID()) {
        if (value != NULL) CFRelease(value);
        return NO;
    }
    CFIndex integerValue = 0;
    BOOL ok = CFNumberGetValue((CFNumberRef)value, kCFNumberCFIndexType, &integerValue);
    CFRelease(value);
    if (ok) *result = integerValue;
    return ok;
}

static BOOL ccCopyAXRange(AXUIElementRef element, CFStringRef attribute, CFRange *result) {
    CFTypeRef value = NULL;
    if (AXUIElementCopyAttributeValue(element, attribute, &value) != kAXErrorSuccess ||
        value == NULL || CFGetTypeID(value) != AXValueGetTypeID()) {
        if (value != NULL) CFRelease(value);
        return NO;
    }
    BOOL ok = AXValueGetValue((AXValueRef)value, kAXValueCFRangeType, result);
    CFRelease(value);
    return ok;
}

static BOOL ccIsComposerGeometry(AXUIElementRef element, CGRect windowFrame, CGRect *elementFrame) {
    CGRect frame = CGRectZero;
    Boolean settable = false;
    AXUIElementIsAttributeSettable(element, kAXValueAttribute, &settable);
    if (!settable || !ccCopyAXRect(element, &frame) || windowFrame.size.width <= 0 || windowFrame.size.height <= 0) {
        return NO;
    }
    NSString *role = ccCopyAXString(element, kAXRoleAttribute);
    BOOL isTextInput = [role isEqualToString:(__bridge NSString *)kAXTextAreaRole] ||
                       [role isEqualToString:(__bridge NSString *)kAXTextFieldRole];
    double relativeY = (CGRectGetMidY(frame) - CGRectGetMinY(windowFrame)) / windowFrame.size.height;
    double relativeWidth = frame.size.width / windowFrame.size.width;
    BOOL insideWindow = CGRectGetMidX(frame) >= CGRectGetMinX(windowFrame) &&
                        CGRectGetMidX(frame) <= CGRectGetMaxX(windowFrame) &&
                        CGRectGetMidY(frame) >= CGRectGetMinY(windowFrame) &&
                        CGRectGetMidY(frame) <= CGRectGetMaxY(windowFrame);
    BOOL valid = isTextInput && insideWindow && relativeY >= 0.72 && relativeWidth >= 0.42 &&
                 frame.size.height >= 20 && frame.size.height <= windowFrame.size.height * 0.30;
    if (valid && elementFrame != NULL) *elementFrame = frame;
    return valid;
}

typedef struct {
    AXUIElementRef element;
    CGRect frame;
    double score;
    double secondScore;
    int candidates;
    int visited;
    NSMutableArray *diagnostics;
} CCComposerSearch;

static void ccFindComposerCandidate(AXUIElementRef element, CGRect windowFrame, int depth, CCComposerSearch *search) {
    if (element == NULL || depth > 24 || search->visited++ > 6000) {
        return;
    }

    NSString *role = ccCopyAXString(element, kAXRoleAttribute);
    BOOL isTextInput = [role isEqualToString:(__bridge NSString *)kAXTextAreaRole] ||
                       [role isEqualToString:(__bridge NSString *)kAXTextFieldRole];
    if (isTextInput) {
        CGRect frame = CGRectZero;
        Boolean settable = false;
        AXUIElementIsAttributeSettable(element, kAXValueAttribute, &settable);
        BOOL hasFrame = ccCopyAXRect(element, &frame);
        if (hasFrame && windowFrame.size.width > 0 && windowFrame.size.height > 0 && search->diagnostics.count < 16) {
            NSString *value = ccCopyAXString(element, kAXValueAttribute);
            NSString *placeholder = ccCopyAXString(element, kAXPlaceholderValueAttribute);
            double diagnosticY = (CGRectGetMidY(frame) - CGRectGetMinY(windowFrame)) / windowFrame.size.height;
            double diagnosticWidth = frame.size.width / windowFrame.size.width;
            [search->diagnostics addObject:[NSString stringWithFormat:
                @"%@{set=%@,v=%lu,p=%lu,x=%.0f,y=%.0f,w=%.0f,h=%.0f,ry=%.2f,rw=%.2f}",
                role,
                settable ? @"1" : @"0",
                (unsigned long)value.length,
                (unsigned long)placeholder.length,
                frame.origin.x, frame.origin.y, frame.size.width, frame.size.height,
                diagnosticY, diagnosticWidth]];
        }
        if (settable && hasFrame && windowFrame.size.width > 0 && windowFrame.size.height > 0) {
            double relativeY = (CGRectGetMidY(frame) - CGRectGetMinY(windowFrame)) / windowFrame.size.height;
            double relativeWidth = frame.size.width / windowFrame.size.width;
            BOOL insideWindow = CGRectGetMidX(frame) >= CGRectGetMinX(windowFrame) &&
                                CGRectGetMidX(frame) <= CGRectGetMaxX(windowFrame) &&
                                CGRectGetMidY(frame) >= CGRectGetMinY(windowFrame) &&
                                CGRectGetMidY(frame) <= CGRectGetMaxY(windowFrame);
            // The thread composer is a broad text area in the lower half of
            // Codex's focused window. This excludes sidebar title editors,
            // search fields, and off-screen Chromium accessibility nodes.
            if (insideWindow && relativeY >= 0.48 && relativeWidth >= 0.28 &&
                frame.size.height >= 20 && frame.size.height <= windowFrame.size.height * 0.42) {
                double score = relativeY * 100.0 + relativeWidth * 45.0 +
                               ([role isEqualToString:(__bridge NSString *)kAXTextAreaRole] ? 12.0 : 0.0);
                search->candidates++;
                if (score > search->score) {
                    search->secondScore = search->score;
                    if (search->element != NULL) CFRelease(search->element);
                    search->element = (AXUIElementRef)CFRetain(element);
                    search->frame = frame;
                    search->score = score;
                } else if (score > search->secondScore) {
                    search->secondScore = score;
                }
            }
        }
    }

    CFTypeRef childrenValue = NULL;
    if (AXUIElementCopyAttributeValue(element, kAXChildrenAttribute, &childrenValue) != kAXErrorSuccess ||
        childrenValue == NULL || CFGetTypeID(childrenValue) != CFArrayGetTypeID()) {
        if (childrenValue != NULL) CFRelease(childrenValue);
        return;
    }
    CFArrayRef children = (CFArrayRef)childrenValue;
    CFIndex count = CFArrayGetCount(children);
    for (CFIndex index = 0; index < count; index++) {
        CFTypeRef child = CFArrayGetValueAtIndex(children, index);
        if (child != NULL && CFGetTypeID(child) == AXUIElementGetTypeID()) {
            ccFindComposerCandidate((AXUIElementRef)child, windowFrame, depth + 1, search);
        }
    }
    CFRelease(childrenValue);
}

static void ccPostKey(CGEventSourceRef source, CGKeyCode code, CGEventFlags flags) {
    CGEventRef down = CGEventCreateKeyboardEvent(source, code, true);
    CGEventRef up = CGEventCreateKeyboardEvent(source, code, false);
    CGEventSetFlags(down, flags);
    CGEventSetFlags(up, flags);
    CGEventPost(kCGHIDEventTap, down);
    CGEventPost(kCGHIDEventTap, up);
    CFRelease(down);
    CFRelease(up);
}

static BOOL ccTypeUnicode(CGEventSourceRef source, NSString *message) {
    NSUInteger length = message.length;
    unichar buffer[20];
    for (NSUInteger offset = 0; offset < length; offset += 20) {
        NSUInteger count = MIN((NSUInteger)20, length - offset);
        [message getCharacters:buffer range:NSMakeRange(offset, count)];
        CGEventRef down = CGEventCreateKeyboardEvent(source, 0, true);
        CGEventRef up = CGEventCreateKeyboardEvent(source, 0, false);
        if (down == NULL || up == NULL) {
            if (down != NULL) CFRelease(down);
            if (up != NULL) CFRelease(up);
            return NO;
        }
        CGEventKeyboardSetUnicodeString(down, count, buffer);
        CGEventKeyboardSetUnicodeString(up, count, buffer);
        CGEventPost(kCGHIDEventTap, down);
        CGEventPost(kCGHIDEventTap, up);
        CFRelease(down);
        CFRelease(up);
        usleep(1000);
    }
    return YES;
}

static NSString *ccAXElementMetadata(AXUIElementRef element) {
    NSString *role = ccCopyAXString(element, kAXRoleAttribute);
    NSString *subrole = ccCopyAXString(element, kAXSubroleAttribute);
    NSString *value = ccCopyAXString(element, kAXValueAttribute);
    NSString *placeholder = ccCopyAXString(element, kAXPlaceholderValueAttribute);
    NSString *title = ccCopyAXString(element, kAXTitleAttribute);
    NSString *description = ccCopyAXString(element, kAXDescriptionAttribute);
    NSString *help = ccCopyAXString(element, kAXHelpAttribute);
    Boolean settable = false;
    AXUIElementIsAttributeSettable(element, kAXValueAttribute, &settable);
    NSInteger characterCount = -1;
    ccCopyAXInteger(element, CFSTR("AXNumberOfCharacters"), &characterCount);
    CGRect frame = CGRectZero;
    BOOL hasFrame = ccCopyAXRect(element, &frame);
    CFArrayRef attributeNames = NULL;
    NSString *attributes = @"";
    if (AXUIElementCopyAttributeNames(element, &attributeNames) == kAXErrorSuccess && attributeNames != NULL) {
        attributes = [(__bridge NSArray *)attributeNames componentsJoinedByString:@","];
        CFRelease(attributeNames);
    }
    return [NSString stringWithFormat:
        @"role=%@,subrole=%@,set=%@,n=%ld,v=%lu,p=%lu,t=%lu,d=%lu,h=%lu,frame=%@,attrs=[%@]",
        role.length == 0 ? @"none" : role,
        subrole.length == 0 ? @"none" : subrole,
        settable ? @"1" : @"0",
        (long)characterCount,
        (unsigned long)value.length,
        (unsigned long)placeholder.length,
        (unsigned long)title.length,
        (unsigned long)description.length,
        (unsigned long)help.length,
        hasFrame ? NSStringFromRect(NSRectFromCGRect(frame)) : @"none",
        attributes];
}

int ccCodexAccessibilityProbe(char **detail) {
    @autoreleasepool {
        if (!AXIsProcessTrusted()) {
            ccSetDetail(detail, @"accessibility-permission-required");
            return 1;
        }
        NSRunningApplication *front = NSWorkspace.sharedWorkspace.frontmostApplication;
        if (front == nil || ![front.bundleIdentifier isEqualToString:@"com.openai.codex"]) {
            ccSetDetail(detail, [NSString stringWithFormat:@"wrong-front-app:%@", front.bundleIdentifier ?: @"none"]);
            return 2;
        }
        AXUIElementRef app = AXUIElementCreateApplication(front.processIdentifier);
        CFTypeRef focusedValue = NULL;
        AXError error = AXUIElementCopyAttributeValue(app, kAXFocusedUIElementAttribute, &focusedValue);
        CFRelease(app);
        if (error != kAXErrorSuccess || focusedValue == NULL || CFGetTypeID(focusedValue) != AXUIElementGetTypeID()) {
            if (focusedValue != NULL) CFRelease(focusedValue);
            ccSetDetail(detail, [NSString stringWithFormat:@"no-focused-element:%d", error]);
            return 3;
        }
        AXUIElementRef current = (AXUIElementRef)focusedValue;
        NSMutableArray *chain = [NSMutableArray array];
        for (int depth = 0; depth < 10 && current != NULL; depth++) {
            [chain addObject:[NSString stringWithFormat:@"%d{%@}", depth, ccAXElementMetadata(current)]];
            CFTypeRef parentValue = NULL;
            AXError parentError = AXUIElementCopyAttributeValue(current, kAXParentAttribute, &parentValue);
            if (depth == 0) CFRelease(focusedValue);
            else CFRelease(current);
            if (parentError != kAXErrorSuccess || parentValue == NULL || CFGetTypeID(parentValue) != AXUIElementGetTypeID()) {
                if (parentValue != NULL) CFRelease(parentValue);
                current = NULL;
            } else {
                current = (AXUIElementRef)parentValue;
            }
        }
        if (current != NULL) CFRelease(current);
        ccSetDetail(detail, [chain componentsJoinedByString:@" -> "]);
        return 0;
    }
}

int ccCodexAccessibilitySelectionProbe(char **detail) {
    @autoreleasepool {
        if (!AXIsProcessTrusted()) {
            ccSetDetail(detail, @"accessibility-permission-required");
            return 1;
        }
        NSRunningApplication *front = NSWorkspace.sharedWorkspace.frontmostApplication;
        if (front == nil || ![front.bundleIdentifier isEqualToString:@"com.openai.codex"]) {
            ccSetDetail(detail, [NSString stringWithFormat:@"wrong-front-app:%@", front.bundleIdentifier ?: @"none"]);
            return 2;
        }
        AXUIElementRef app = AXUIElementCreateApplication(front.processIdentifier);
        CFTypeRef focusedValue = NULL;
        CFTypeRef windowValue = NULL;
        AXError focusedError = AXUIElementCopyAttributeValue(app, kAXFocusedUIElementAttribute, &focusedValue);
        if (focusedError != kAXErrorSuccess || focusedValue == NULL || CFGetTypeID(focusedValue) != AXUIElementGetTypeID() ||
            AXUIElementCopyAttributeValue((AXUIElementRef)focusedValue, kAXWindowAttribute, &windowValue) != kAXErrorSuccess ||
            windowValue == NULL || CFGetTypeID(windowValue) != AXUIElementGetTypeID()) {
            if (windowValue != NULL) CFRelease(windowValue);
            if (focusedValue != NULL) CFRelease(focusedValue);
            CFRelease(app);
            ccSetDetail(detail, @"focused-composer-unavailable");
            return 3;
        }
        CGRect windowFrame = CGRectZero;
        CGRect composerFrame = CGRectZero;
        BOOL valid = ccCopyAXRect((AXUIElementRef)windowValue, &windowFrame) &&
                     ccIsComposerGeometry((AXUIElementRef)focusedValue, windowFrame, &composerFrame);
        CFRelease(windowValue);
        CFRelease(app);
        if (!valid) {
            CFRelease(focusedValue);
            ccSetDetail(detail, @"focused-element-failed-composer-geometry");
            return 4;
        }

        CFRange before = CFRangeMake(-1, -1);
        CFRange after = CFRangeMake(-1, -1);
        ccCopyAXRange((AXUIElementRef)focusedValue, kAXSelectedTextRangeAttribute, &before);
        CGEventSourceRef source = CGEventSourceCreate(kCGEventSourceStateHIDSystemState);
        if (source == NULL) {
            CFRelease(focusedValue);
            ccSetDetail(detail, @"event-source-unavailable");
            return 5;
        }
        CGEventSourceSetLocalEventsSuppressionInterval(source, 0);
        ccPostKey(source, 0, kCGEventFlagMaskCommand);
        usleep(100000);
        NSString *selected = ccCopyAXString((AXUIElementRef)focusedValue, kAXSelectedTextAttribute);
        ccCopyAXRange((AXUIElementRef)focusedValue, kAXSelectedTextRangeAttribute, &after);
        ccPostKey(source, 124, 0);
        CFRelease(source);
        CFRelease(focusedValue);
        ccSetDetail(detail, [NSString stringWithFormat:
            @"before={%ld,%ld},after={%ld,%ld},selected-length=%lu,frame=%@",
            before.location, before.length, after.location, after.length,
            (unsigned long)selected.length,
            NSStringFromRect(NSRectFromCGRect(composerFrame))]);
        return 0;
    }
}

int ccCodexAccessibilitySubmit(const char *message, int composerKnownEmpty, char **detail) {
    @autoreleasepool {
        NSDictionary *trustOptions = @{(__bridge NSString *)kAXTrustedCheckOptionPrompt: @YES};
        if (!AXIsProcessTrustedWithOptions((__bridge CFDictionaryRef)trustOptions)) {
            ccSetDetail(detail, @"accessibility-permission-required");
            return CCCodexAccessibilityPermission;
        }

        NSRunningApplication *front = NSWorkspace.sharedWorkspace.frontmostApplication;
        if (front == nil || ![front.bundleIdentifier isEqualToString:@"com.openai.codex"]) {
            ccSetDetail(detail, [NSString stringWithFormat:@"wrong-front-app:%@", front.bundleIdentifier ?: @"none"]);
            return CCCodexAccessibilityWrongApp;
        }

        AXUIElementRef app = AXUIElementCreateApplication(front.processIdentifier);
        CCComposerSearch composerSearch = {0};
        composerSearch.diagnostics = [NSMutableArray array];

        // Chromium exposes the contenteditable composer as a virtual focused
        // element that may not appear in the focused window's AXChildren
        // tree. Validate that virtual element against its own AXWindow frame
        // before falling back to a recursive window search.
        CFTypeRef focusedValue = NULL;
        if (AXUIElementCopyAttributeValue(app, kAXFocusedUIElementAttribute, &focusedValue) == kAXErrorSuccess &&
            focusedValue != NULL && CFGetTypeID(focusedValue) == AXUIElementGetTypeID()) {
            CFTypeRef elementWindowValue = NULL;
            CGRect elementWindowFrame = CGRectZero;
            CGRect focusedFrame = CGRectZero;
            if (AXUIElementCopyAttributeValue((AXUIElementRef)focusedValue, kAXWindowAttribute, &elementWindowValue) == kAXErrorSuccess &&
                elementWindowValue != NULL && CFGetTypeID(elementWindowValue) == AXUIElementGetTypeID() &&
                ccCopyAXRect((AXUIElementRef)elementWindowValue, &elementWindowFrame) &&
                ccIsComposerGeometry((AXUIElementRef)focusedValue, elementWindowFrame, &focusedFrame)) {
                composerSearch.element = (AXUIElementRef)CFRetain(focusedValue);
                composerSearch.frame = focusedFrame;
                composerSearch.score = 1000;
                composerSearch.candidates = 1;
            }
            if (elementWindowValue != NULL) CFRelease(elementWindowValue);
        }
        if (focusedValue != NULL) CFRelease(focusedValue);

        CFTypeRef windowValue = NULL;
        AXError windowError = AXUIElementCopyAttributeValue(app, kAXFocusedWindowAttribute, &windowValue);
        CGRect windowFrame = CGRectZero;
        if (windowError != kAXErrorSuccess || windowValue == NULL ||
            CFGetTypeID(windowValue) != AXUIElementGetTypeID() ||
            !ccCopyAXRect((AXUIElementRef)windowValue, &windowFrame)) {
            if (windowValue != NULL) CFRelease(windowValue);
            CFRelease(app);
            ccSetDetail(detail, [NSString stringWithFormat:@"no-focused-window:%d", windowError]);
            return CCCodexAccessibilityNoFocus;
        }

        if (composerSearch.element == NULL) {
            ccFindComposerCandidate((AXUIElementRef)windowValue, windowFrame, 0, &composerSearch);
        }
        CFRelease(windowValue);
        CFRelease(app);
        if (composerSearch.element == NULL) {
            ccSetDetail(detail, [NSString stringWithFormat:
                @"no-composer-candidate:visited=%d,inputs=[%@]",
                composerSearch.visited,
                [composerSearch.diagnostics componentsJoinedByString:@";"]]);
            return CCCodexAccessibilityNoFocus;
        }
        if (composerSearch.secondScore > 0 && composerSearch.score - composerSearch.secondScore < 5.0) {
            ccSetDetail(detail, [NSString stringWithFormat:
                @"ambiguous-composer-candidates:count=%d,best=%.1f,second=%.1f",
                composerSearch.candidates, composerSearch.score, composerSearch.secondScore]);
            CFRelease(composerSearch.element);
            return CCCodexAccessibilityNoFocus;
        }

        AXUIElementRef focused = composerSearch.element;
        AXError focusError = AXUIElementSetAttributeValue(focused, kAXFocusedAttribute, kCFBooleanTrue);
        if (focusError != kAXErrorSuccess) {
            ccSetDetail(detail, [NSString stringWithFormat:@"focus-composer-failed:%d", focusError]);
            CFRelease(focused);
            return CCCodexAccessibilityNoFocus;
        }
        usleep(50000);
        NSString *role = ccCopyAXString(focused, kAXRoleAttribute);
        BOOL validRole = [role isEqualToString:(__bridge NSString *)kAXTextAreaRole] ||
                         [role isEqualToString:(__bridge NSString *)kAXTextFieldRole];
        if (!validRole) {
            ccSetDetail(detail, [NSString stringWithFormat:@"focused-role:%@", role.length == 0 ? @"unknown" : role]);
            CFRelease(focused);
            return CCCodexAccessibilityWrongRole;
        }

        NSString *existing = ccCopyAXString(focused, kAXValueAttribute);
        NSString *placeholder = ccCopyAXString(focused, kAXPlaceholderValueAttribute);
        NSString *prompt = message == NULL ? @"" : [NSString stringWithUTF8String:message];
        if (prompt == nil || prompt.length == 0) {
            ccSetDetail(detail, @"empty-message");
            CFRelease(focused);
            return CCCodexAccessibilityInputFailed;
        }
        NSString *normalizedExisting = ccNormalizeComposerValue(existing);
        NSString *normalizedPlaceholder = ccNormalizeComposerValue(placeholder);
        NSString *normalizedPrompt = ccNormalizeComposerValue(prompt);
        BOOL valueIsPlaceholder = normalizedPlaceholder.length > 0 &&
                                  [normalizedExisting isEqualToString:normalizedPlaceholder];
        NSInteger characterCount = -1;
        BOOL hasCharacterCount = ccCopyAXInteger(focused, CFSTR("AXNumberOfCharacters"), &characterCount);
        if (valueIsPlaceholder || (hasCharacterCount && characterCount == 0) || composerKnownEmpty != 0) {
            normalizedExisting = @"";
        }
        if (normalizedExisting.length > 0 && ![normalizedExisting isEqualToString:normalizedPrompt]) {
            Boolean valueSettable = false;
            AXUIElementIsAttributeSettable(focused, kAXValueAttribute, &valueSettable);
            NSString *identifier = ccCopyAXString(focused, kAXIdentifierAttribute);
            ccSetDetail(detail, [NSString stringWithFormat:
                @"unsent-draft-present:role=%@,characters=%ld,value-length=%lu,placeholder-length=%lu,value-settable=%@,identifier=%@",
                role,
                (long)characterCount,
                (unsigned long)existing.length,
                (unsigned long)placeholder.length,
                valueSettable ? @"true" : @"false",
                identifier.length == 0 ? @"none" : identifier]);
            CFRelease(focused);
            return CCCodexAccessibilityDraft;
        }

        CGEventSourceRef source = CGEventSourceCreate(kCGEventSourceStateHIDSystemState);
        if (source == NULL) {
            ccSetDetail(detail, @"event-source-unavailable");
            CFRelease(focused);
            return CCCodexAccessibilityInputFailed;
        }
        CGEventSourceSetLocalEventsSuppressionInterval(source, 0);
        if (normalizedExisting.length == 0) {
            // Chromium contenteditable controls can expose an otherwise empty
            // composer as a newline or zero-width placeholder. Clear only
            // those invisible values before typing the real message.
            if (existing.length > 0 || (hasCharacterCount && characterCount > 0)) {
                ccPostKey(source, 0, kCGEventFlagMaskCommand);
                ccPostKey(source, 51, 0);
            }
        }
        if (normalizedExisting.length == 0 && !ccTypeUnicode(source, prompt)) {
            ccSetDetail(detail, @"unicode-input-failed");
            CFRelease(source);
            CFRelease(focused);
            return CCCodexAccessibilityInputFailed;
        }

        // Give Chromium time to process the synthetic input and verify that
        // the composer now contains real characters before pressing Return.
        NSInteger typedCharacterCount = -1;
        BOOL inputReflected = NO;
        for (int attempt = 0; attempt < 10; attempt++) {
            usleep(50000);
            NSString *typedValue = ccCopyAXString(focused, kAXValueAttribute);
            BOOL countChanged = ccCopyAXInteger(focused, CFSTR("AXNumberOfCharacters"), &typedCharacterCount) &&
                                typedCharacterCount != characterCount;
            BOOL valueMatchesPrompt = [ccNormalizeComposerValue(typedValue) isEqualToString:normalizedPrompt];
            if (countChanged || valueMatchesPrompt) {
                inputReflected = YES;
                break;
            }
        }
        if (!inputReflected) {
            ccSetDetail(detail, [NSString stringWithFormat:@"input-not-reflected:characters=%ld", (long)typedCharacterCount]);
            CFRelease(source);
            CFRelease(focused);
            return CCCodexAccessibilityInputFailed;
        }
        NSRunningApplication *frontAfterInput = NSWorkspace.sharedWorkspace.frontmostApplication;
        if (frontAfterInput == nil || ![frontAfterInput.bundleIdentifier isEqualToString:@"com.openai.codex"]) {
            ccSetDetail(detail, @"focus-changed-before-submit");
            CFRelease(source);
            CFRelease(focused);
            return CCCodexAccessibilityInputFailed;
        }
        ccPostKey(source, 36, 0);
        CFRelease(source);
        CFRelease(focused);
        ccSetDetail(detail, @"submitted:accessibility");
        return CCCodexAccessibilitySubmitted;
    }
}
