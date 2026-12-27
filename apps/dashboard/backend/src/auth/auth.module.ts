import { NativeSignInController } from './native-sign-in.controller';
import { NativeSignInService } from './native-sign-in.service';
import { OAuthSignInController } from './oauth-sign-in.controller';
import { OAuthSignInService } from './oauth-sign-in.service';
import { Module } from '@nestjs/common';
import { AuthController } from './auth.controller';
import { AuditController } from './audit.controller';
import { AuditService } from './audit.service';
import { AuthService } from './auth.service';
import { GithubSignInService } from './github-sign-in.service';
import { GoogleSignInService } from './google-sign-in.service';
import {
  defaultLocalOwnerKeyPath,
  LOCAL_OWNER_KEY_PATH,
  LocalOwnerService,
} from './local-owner.service';
import {
  GoogleAuthController,
  SignInOptionsController,
  LocalOwnerController,
  ProviderAuthController,
} from './provider-auth.controller';

@Module({
  controllers: [
    AuthController,
    ProviderAuthController,
    GoogleAuthController,
    SignInOptionsController,
    LocalOwnerController,
    NativeSignInController,
    AuditController,
    OAuthSignInController,
  ],
  providers: [
    AuditService,
    AuthService,
    GithubSignInService,
    GoogleSignInService,
    LocalOwnerService,
    NativeSignInService,
    OAuthSignInService,
    { provide: LOCAL_OWNER_KEY_PATH, useFactory: defaultLocalOwnerKeyPath },
  ],
  exports: [AuthService],
})
export class AuthModule {}
